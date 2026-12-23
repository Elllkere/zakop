package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/ruleengine"
)

func providerFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	data := strings.Split(routerUCI, "config rule")[0] + fmt.Sprintf(`
config provider 'domains'
 option type 'domain'
 option url 'https://example.test/domains'
 option local_path '%s/domains'
config provider 'ips'
 option type 'ip'
 option url 'https://example.test/ips'
 option local_path '%s/ips'
config rule 'selected'
 option action 'proxy'
 option outbound 'first'
 list domain_provider 'domains'
 list ip_provider 'ips'
config rule 'fallback'
 option action 'proxy'
 option outbound 'second'
 list domain_equals 'node.test'
`, dir, dir)
	if err := os.WriteFile(filepath.Join(dir, "uci"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := compile(options{configPath: filepath.Join(dir, "uci"), outDir: dir}); err != nil {
		t.Fatal(err)
	}
	return dir, data
}

func mockProviderNFT(t *testing.T, dir string) string {
	t.Helper()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "nft"), []byte(`#!/bin/sh
[ "$*" = "-f -" ] || exit 99
cat >> "$LOG"
exit "$FAIL"
`), 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "log")
	t.Setenv("LOG", log)
	return log
}

func TestProviderSetRefresh(t *testing.T) {
	dir, data := providerFixture(t)
	log := mockProviderNFT(t, dir)
	t.Setenv("FAIL", "1")
	before, _ := os.ReadFile(filepath.Join(dir, nftFileName))
	if err := os.WriteFile(filepath.Join(dir, "ips"), []byte("1.2.3.4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := refreshProviders(dir, data, providerChanges{ip: true}, func([]config.Rule) { t.Fatal("published despite nft failure") }); err == nil {
		t.Fatal("expected failure")
	}
	after, _ := os.ReadFile(filepath.Join(dir, nftFileName))
	if string(before) != string(after) {
		t.Fatal("overwrote the active table on error")
	}
	t.Setenv("FAIL", "0")
	for i := 0; i < 2; i++ {
		if err := refreshProviders(dir, data, providerChanges{ip: true}, func([]config.Rule) {}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadFile(log)
	want := "flush set inet zakop rule4_0000\nadd element inet zakop rule4_0000 { 1.2.3.4/32 }\n"
	if string(got) != want+want {
		t.Fatalf("expected one failed, one successful, one no-op refresh, got %s", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "domains"), []byte("node.test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := refreshProviders(dir, data, providerChanges{domain: true}, func([]config.Rule) { t.Fatal("published without core") }); err == nil {
		t.Fatal("expected missing core error")
	}
}

// Keep a stream through the actual Lua router open as node.test switches
// between two loopback echo servers. No privileged TProxy socket is needed.
func TestCoreProviderRefresh(t *testing.T) {
	bin := os.Getenv("XRAY_ZAKOP_BIN")
	if bin == "" {
		t.Skip("set XRAY_ZAKOP_BIN")
	}
	dir, data := providerFixture(t)
	echo := func(prefix string) string {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					io.WriteString(c, prefix)
					io.Copy(c, c)
				}()
			}
		}()
		return ln.Addr().String()
	}
	port, err := freeLocalPort()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "routing.lua")
	cfg := fmt.Sprintf(`{"routing":{"script":%q},
"inbounds":[{"listen":"127.0.0.1","port":%d,"tag":"tproxy-0000-in","protocol":"tunnel","settings":{"network":"tcp","address":"node.test","port":443}}],
"outbounds":[{"tag":"blocked","protocol":"blackhole"},
{"tag":"first","protocol":"freedom","settings":{"redirect":%q,"finalRules":[{"action":"allow","ip":["127.0.0.1"]}]}},
{"tag":"second","protocol":"freedom","settings":{"redirect":%q,"finalRules":[{"action":"allow","ip":["127.0.0.1"]}]}}]}`, script, port, echo("A"), echo("B"))
	path := filepath.Join(dir, "loopback.json")
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "run", "-config", path)
	cmd.Env = append(os.Environ(), "ZAKOP_XRAY_LIVE_ROUTING=1")
	cmd.Stderr, cmd.Stdout = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	if err := waitForPort(port, 4*time.Second); err != nil {
		t.Fatal(err)
	}
	open := func(want string) net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(8 * time.Second))
		io.WriteString(c, "!")
		buf := make([]byte, 2)
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != want+"!" {
			t.Fatalf("route %s: %q, %v", want, buf, err)
		}
		return c
	}
	old := open("B")
	published := make(chan string, 2)
	base, err := config.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := listenProviders(dir, data, referencedCaches(base), func(rules []config.Rule) { published <- ruleengine.DomainDecision(rules, "node.test").Outbound })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	// A failing Lua initialization must leave the active engine intact.
	if err := os.WriteFile(script+".next.lua", []byte("error('bad candidate')"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("unix", script+".sock")
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if err := exchange(c, "prepare", "ready"); err == nil {
		t.Fatal("bad script accepted")
	}
	c.Close()
	open("B")
	// A mixed batch must discard its prepared VM and keep DNS unchanged on
	// nft failure. Retry with exactly the same files to exercise the snapshot.
	mockProviderNFT(t, dir)
	t.Setenv("FAIL", "1")
	if err := os.WriteFile(filepath.Join(dir, "ips"), []byte("8.8.8.8\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "domains"), []byte("node.test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := notifyProviders(dir); err == nil || !strings.Contains(err.Error(), "nft provider update") || len(published) != 0 {
		t.Fatal("mixed batch was not cancelled", err)
	}
	open("B")
	t.Setenv("FAIL", "0")
	for _, step := range []struct{ list, route, tag string }{{"node.test\n", "A", "first"}, {"", "B", "second"}} {
		if step.list == "" {
			if err := os.WriteFile(filepath.Join(dir, "domains"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := notifyProviders(dir); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-published:
			if got != step.tag {
				t.Fatalf("DNS chose %s", got)
			}
		default:
			t.Fatal("DNS policy not published")
		}
		if err := notifyProviders(dir); err != nil || len(published) > 0 {
			t.Fatal("unexpected repeat publish", err)
		}
		open(step.route)
		io.WriteString(old, "?")
		buf := make([]byte, 1)
		if _, err := io.ReadFull(old, buf); err != nil || string(buf) != "?" {
			t.Fatalf("stream interrupted: %q %v", buf, err)
		}
	}
}

func TestHotScriptKeepsProcdRevision(t *testing.T) {
	dir, _ := providerFixture(t)
	opts := options{configPath: filepath.Join(dir, "uci"), outDir: dir}
	revision := func() string {
		data, err := os.ReadFile(filepath.Join(dir, "routing.revision"))
		if err != nil || len(data) == 0 {
			t.Fatal("missing procd revision", err)
		}
		return string(data)
	}
	first := revision()
	if err := os.WriteFile(filepath.Join(dir, "domains"), []byte("node.test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(opts.configPath)
	if err != nil {
		t.Fatal(err)
	}
	files, err := buildXrayPolicy(cfg, nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the core publishing a script without a procd submission.
	if err := os.WriteFile(files[0].path, files[0].data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := compile(opts); err != nil {
		t.Fatal(err)
	}
	if revision() != first {
		t.Fatal("already active provider update changed procd revision")
	}
	if err := os.WriteFile(filepath.Join(dir, "domains"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := compile(opts); err != nil {
		t.Fatal(err)
	}
	if revision() == first {
		t.Fatal("out-of-band policy edit did not change procd revision")
	}
}
