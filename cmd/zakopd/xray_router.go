package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/dnsproxy"
	"github.com/elllkere/zakop/internal/importer"
	"github.com/elllkere/zakop/internal/xray"
)

// Write a standalone experiment. No production paths, procd or firewall calls.
func commandXrayCompile(args []string) error {
	fs := flag.NewFlagSet("zakopd xray-compile", flag.ContinueOnError)
	path := fs.String("config", "", "path to UCI configuration")
	out := fs.String("out-dir", "", "new private directory")
	file := fs.String("file", "", "optional original share link or subscription")
	node := fs.Int("node", 0, "link number (1-based)")
	tag := fs.String("tag", "", "substitute the link for this concrete tag in the experiment")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *path == "" || *out == "" || (*file == "") != (*tag == "") || (*file == "" && *node != 0) {
		return fmt.Errorf("usage: zakopd xray-compile -config PATH -out-dir NEW_DIR [-tag TAG -file FILE [-node N]]")
	}
	cfg, err := config.LoadFile(*path)
	if err != nil {
		return err
	}
	printWarnings(cfg)
	overrides := map[string]importer.Profile{}
	if *file != "" {
		p, err := readXrayProfile(*file, *node)
		if err != nil {
			return err
		}
		overrides[*tag] = p
	}
	dir, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	files, err := buildXrayFiles(cfg, overrides, dir)
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	// Publish JSON last so an incomplete bundle has no runnable entry point.
	for _, entry := range files {
		if err := writePrivate(entry.path, entry.data); err != nil {
			return err
		}
	}
	return nil
}

// Run the policy forwarder and optional pool manager. Xray owns FakeDNS and TLS.
func commandXrayDNS(args []string) error {
	fs := flag.NewFlagSet("zakopd xray-dns", flag.ContinueOnError)
	bin := fs.String("xray-bin", "/usr/libexec/zakop/xray", "Xray binary for pool control")
	path := fs.String("config", "", "path to UCI configuration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" || fs.NArg() != 0 {
		return fmt.Errorf("usage: zakopd xray-dns -config PATH [-xray-bin PATH]")
	}
	return runDNS(*path, *bin, "")
}

func runDNS(path, bin, dir string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	startup := string(raw)
	cfg, err := config.Parse(startup)
	if err != nil {
		return err
	}
	active := referencedCaches(cfg)
	if err := config.LoadRuleDomainFiles(&cfg); err != nil {
		return err
	}
	if err := xray.ValidateRouter(cfg); err != nil {
		return err
	}
	p := dnsproxy.New(cfg)
	p.RealUpstreamTCP = cfg.Main.DNSUpstream().Protocol != "udp"
	p.FilterAAAAForFakeIP = true
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if dir != "" {
		dir, err = filepath.Abs(dir)
		if err != nil {
			return err
		}
		closeServer, err := listenProviders(dir, startup, active, p.LiveRules())
		if err != nil {
			return err
		}
		defer closeServer()
	}
	if len(cfg.OutboundPools) == 0 {
		return p.Run(ctx)
	}
	manager, err := xray.NewPoolManager(cfg, bin, func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) })
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx) }()
	err = p.Run(ctx)
	stop()
	if poolErr := <-done; err == nil {
		err = poolErr
	}
	return err
}

type xrayFile struct {
	path string
	data []byte
}

func buildXrayFiles(cfg config.Config, overrides map[string]importer.Profile, dir string) ([]xrayFile, error) {
	files, err := buildXrayPolicy(cfg, overrides, dir)
	if err != nil {
		return nil, err
	}
	nftText, err := compileNFT(cfg)
	if err != nil {
		return nil, err
	}
	return append([]xrayFile{{filepath.Join(dir, nftFileName), []byte(nftText)}}, files...), nil
}

func buildXrayPolicy(cfg config.Config, overrides map[string]importer.Profile, dir string) ([]xrayFile, error) {
	scriptPath := filepath.Join(dir, "routing.lua")
	router, script, err := xray.BuildRouter(cfg, overrides, scriptPath)
	if err != nil {
		return nil, err
	}
	for i, tag := range router.BlockedProfiles {
		if i >= 8 {
			fmt.Fprintf(os.Stderr, "%d more incompatible Xray outbounds blocked\n", len(router.BlockedProfiles)-i)
			break
		}
		fmt.Fprintf(os.Stderr, "incompatible Xray outbound %q blocked, check Outbounds\n", tag)
	}
	for tag, note := range router.ProbeWarnings {
		if note.ConnectivityIgnored {
			fmt.Fprintf(os.Stderr, "Xray outbound %q skipped invalid direct connectivity URL\n", tag)
		}
		if note.SharedWith != "" {
			fmt.Fprintf(os.Stderr, "Xray outbound %q shares pingConfig with %q\n", tag, note.SharedWith)
		}
	}
	data, err := json.MarshalIndent(router, "", "  ")
	if err != nil {
		return nil, err
	}
	return []xrayFile{{scriptPath, script}, {filepath.Join(dir, "xray.json"), data}}, nil
}

// Apply must use the exact policy that was compiled before the core started.
// A concurrent change to UCI or a provider requires a fresh service reload.
func xrayRuntime(cfg config.Config, opts options, verify bool) error {
	dir, err := filepath.Abs(opts.outDir)
	if err != nil {
		return err
	}
	if !verify {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		lock, err := lockDir(dir)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	files, err := buildXrayFiles(cfg, nil, dir)
	if err != nil {
		return err
	}
	if verify {
		for _, file := range files {
			current, err := os.ReadFile(file.path)
			if err != nil || !bytes.Equal(current, file.data) {
				return fmt.Errorf("Xray policy changed since startup, reload required")
			}
		}
		return nil
	}
	tmp, err := os.MkdirTemp(dir, ".xray-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// procd records file hashes when submitting an instance. Watch a revision
	// that changes only when a normal compile replaces the active script.
	// Otherwise a later unrelated reload would restart an already updated core.
	for _, f := range files {
		if filepath.Base(f.path) == "routing.lua" {
			revision := filepath.Join(dir, "routing.revision")
			current, readErr := os.ReadFile(f.path)
			if _, err := os.Stat(revision); err != nil || readErr != nil || !bytes.Equal(current, f.data) {
				files = append(files, xrayFile{revision, []byte(filepath.Base(tmp))})
			}
			break
		}
	}
	for _, f := range files {
		if err := writePrivate(filepath.Join(tmp, filepath.Base(f.path)), f.data); err != nil {
			return err
		}
	}
	for _, f := range files {
		if err := os.Rename(filepath.Join(tmp, filepath.Base(f.path)), f.path); err != nil {
			return err
		}
	}
	return nil
}

func checkXray(bin, path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, bin, "run", "-test", "-config", path).CombinedOutput(); err != nil {
		return fmt.Errorf("Xray validation: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}
