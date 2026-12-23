package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/nft"
	"github.com/elllkere/zakop/internal/provider"
)

// Directory locks serialize publication without leaving lock files on flash.
func lockDir(path string) (*os.File, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

// Cron jobs may finish simultaneously. Serialize publication (not downloads)
// so two metadata read-modify-write cycles cannot clobber one another.
func saveProvider(path string, p config.Provider, items []string) error {
	lock, err := lockDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer lock.Close()
	cache, err := provider.WriteCache(p, items)
	if err != nil {
		return err
	}
	return provider.UpdateMetadata(path, p.Name, cache, len(items))
}

const providerSocket = "providers.sock"

// A stopped service only needs the new cache for its next start. Errors from
// a running instance are returned to LuCI without falling back to restart.
func notifyProviders(dir string) error {
	c, err := net.DialTimeout("unix", filepath.Join(dir, providerSocket), 3*time.Second)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("providers cached, no active zakopd")
		return nil
	}
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Minute))
	return exchange(c, "apply", "ok")
}

func exchange(c net.Conn, request, want string) error {
	if _, err := fmt.Fprintln(c, request); err != nil {
		return err
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return err
	}
	if strings.TrimSpace(line) != want {
		return fmt.Errorf("%s: %s", request, strings.TrimSpace(line))
	}
	return nil
}

// Cache files are atomically replaced only when their normalized contents
// change. Check the identities of referenced files before rebuilding large
// policies. A failed refresh never advances the snapshot.
type providerChanges struct{ ip, domain bool }
type cacheEntry struct {
	info os.FileInfo
	providerChanges
}
type cacheSnapshot map[string]cacheEntry

func referencedCaches(cfg config.Config) cacheSnapshot {
	files := cacheSnapshot{}
	if cfg.Main.RoutingMode != "global" {
		for _, rule := range cfg.EffectiveRules() {
			if !rule.Enabled {
				continue
			}
			for _, names := range [][]string{rule.DomainProviders, rule.IPProviders, rule.Providers} {
				for _, name := range names {
					if p, ok := cfg.ProviderByName(name); ok {
						entry := files[p.CachePath()]
						if p.Type == "domain" {
							entry.domain = true
						} else {
							entry.ip = true
						}
						files[p.CachePath()] = entry
					}
				}
			}
		}
	}
	initial, _ := files.scan()
	return initial
}

func (files cacheSnapshot) scan() (cacheSnapshot, providerChanges) {
	next := cacheSnapshot{}
	var changed providerChanges
	for path, entry := range files {
		old := entry.info
		info, err := os.Stat(path)
		entry.info = info
		next[path] = entry
		if os.IsNotExist(err) && old == nil {
			continue
		}
		if err != nil || old == nil || !os.SameFile(info, old) || info.Size() != old.Size() || !info.ModTime().Equal(old.ModTime()) {
			changed.ip = changed.ip || entry.ip
			changed.domain = changed.domain || entry.domain
		}
	}
	return next, changed
}

// Serialize refreshes inside the running DNS service. The caller supplies
// neither config nor file paths. Re-expand only the configuration we started
// with, so a provider download can never apply pending UCI routing edits.
func listenProviders(dir, startup string, active cacheSnapshot, publish func([]config.Rule)) (func(), error) {
	socket := filepath.Join(dir, providerSocket)
	_ = os.Remove(socket)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.SetReadDeadline(time.Now().Add(3 * time.Second))
			if line, _ := bufio.NewReader(c).ReadString('\n'); line == "apply\n" {
				next, changed := active.scan()
				if changed.ip || changed.domain {
					err = refreshProviders(dir, startup, changed, publish)
				}
				if err != nil {
					fmt.Fprintln(os.Stderr, "provider refresh:", err)
					fmt.Fprintln(c, err)
				} else {
					active = next
					fmt.Fprintln(c, "ok")
				}
			}
			c.Close()
		}
	}()
	return func() { ln.Close(); <-done }, nil
}

func refreshProviders(dir, startup string, changed providerChanges, publish func([]config.Rule)) error {
	// A normal compile or startup apply must never interleave file
	// publication with a live refresh.
	lock, err := lockDir(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, err := config.Parse(startup)
	if err != nil {
		return err
	}
	var files []xrayFile
	if changed.domain {
		if err := config.LoadRuleDomainFiles(&cfg); err != nil {
			return err
		}
		files, err = buildXrayPolicy(cfg, nil, dir)
		if err != nil {
			return err
		}
	}
	if changed.ip {
		text, err := compileNFT(cfg)
		if err != nil {
			return err
		}
		files = append(files, xrayFile{filepath.Join(dir, nftFileName), []byte(text)})
	}
	var script, table xrayFile
	var oldTable []byte
	for _, f := range files {
		current, err := os.ReadFile(f.path)
		if err != nil {
			return err
		}
		if bytes.Equal(f.data, current) {
			continue
		}
		switch filepath.Base(f.path) {
		case "routing.lua":
			script = f
		case nftFileName:
			table, oldTable = f, current
		default:
			return fmt.Errorf("Xray configuration changed, reload required")
		}
	}

	var apply, undo string
	if table.path != "" {
		apply, undo, err = nft.RuleSetChanges(string(oldTable), string(table.data))
		if err != nil {
			return err
		}
		tmp := table.path + ".next"
		_ = os.Remove(tmp)
		if err := writePrivate(tmp, table.data); err != nil {
			return err
		}
		defer os.Remove(tmp)
	}
	var core net.Conn
	if script.path != "" {
		tmp := script.path + ".next.lua"
		_ = os.Remove(tmp)
		if err := writePrivate(tmp, script.data); err != nil {
			return err
		}
		defer os.Remove(tmp)
		core, err = net.DialTimeout("unix", script.path+".sock", 3*time.Second)
		if err != nil {
			return fmt.Errorf("Xray provider reload unavailable: %w", err)
		}
		defer core.Close()
		core.SetDeadline(time.Now().Add(150 * time.Second))
		if err := exchange(core, "prepare", "ready"); err != nil {
			return err
		}
	}
	// A single nft batch leaves the old sets intact on failure. Closing
	// the uncommitted connection discards the prepared Lua VM in Xray.
	if apply != "" {
		if err := applySets(apply); err != nil {
			return err
		}
		if err := os.Rename(table.path+".next", table.path); err != nil {
			return errors.Join(err, applySets(undo))
		}
	}
	if core != nil {
		if err := exchange(core, "commit", "ok"); err != nil {
			// A lost acknowledgement after a successful rename must not
			// leave DNS on the previous policy.
			active, readErr := os.ReadFile(script.path)
			if readErr != nil || !bytes.Equal(active, script.data) {
				if apply != "" {
					if rollback := applySets(undo); rollback != nil {
						return errors.Join(err, rollback)
					}
					tmp := table.path + ".next"
					if restore := writePrivate(tmp, oldTable); restore != nil {
						return errors.Join(err, restore)
					}
					err = errors.Join(err, os.Rename(tmp, table.path))
				}
				return err
			}
		}
	}
	if changed.domain {
		publish(cfg.EffectiveRules())
	}
	return nil
}

func applySets(batch string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(batch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft provider update: %w: %.512s", err, out)
	}
	return nil
}
