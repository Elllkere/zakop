package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/proxyroute"
	"github.com/elllkere/zakop/internal/xray"
)

const routerUCI = `
config main 'main'
 option enabled '1'
 option tproxy_port '21001'
 option real_dns_mode 'proxy'
 option real_dns_outbound 'second'
config outbound 'first'
 option type 'trojan'
 option server '127.0.0.1'
 option port '12345'
 option password 'secret'
config outbound 'second'
 option type 'trojan'
 option server '127.0.0.1'
 option port '12346'
 option password 'secret2'
config client 'office'
 option ip '192.168.8.12'
 option policy 'default'
config rule 'web'
 option action 'proxy'
 option outbound 'second'
 list domain_ends_with '.test'
 list exclude_domain_equals 'skip.test'
 list ip_cidr '192.0.2.0/24'
config client_rule 'override'
 option client_ip '192.168.8.12'
 option override 'web'
 option action 'proxy'
 option outbound 'first'
`

func TestPacketPolicyIndependentOfCore(t *testing.T) {
	for _, mode := range []string{"custom", "simple", "global"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "zakop")
			data := strings.Replace(routerUCI, "option enabled '1'", "option enabled '1'\n option routing_mode '"+mode+"'\n option simple_action 'proxy'\n option simple_outbound 'second'\n list simple_ip_cidr '203.0.113.0/24'\n list simple_domain_equals 'simple.test'", 1)
			data += `
config client 'bypass'
 option ip '192.168.8.13'
 option policy 'direct'
config client 'force'
 option ip '192.168.8.14'
 option policy 'proxy'
 option outbound 'second'
`
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, rulesPath, _, err := compile(options{configPath: path, outDir: filepath.Join(dir, "xray")})
			if err != nil {
				t.Fatal(err)
			}
			rules, err := os.ReadFile(rulesPath)
			if err != nil {
				t.Fatal(err)
			}
			want, err := compileNFT(cfg)
			if err != nil {
				t.Fatal(err)
			}
			xr := string(rules)
			if xr != want || !strings.Contains(xr, "ip saddr @direct_clients4 counter return") || !strings.Contains(xr, "ct status dnat counter return") || strings.Contains(xr, "hook output") {
				t.Fatal("packet policy or bypass changed")
			}
		})
	}
}

func TestXrayCompile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "zakop")
	links := filepath.Join(dir, "links")
	out := filepath.Join(dir, "bundle")
	if err := os.WriteFile(path, []byte(routerUCI), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(links, []byte("vless://a3482e88-686a-4a58-8126-99c9df64b060@127.0.0.1:443?security=tls&sni=example.test&type=xhttp&mode=packet-up"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"xray-compile", "-config", path, "-out-dir", out, "-file", links, "-tag", "second"}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	if err := run(args); err == nil {
		t.Fatal("overwrote a previous bundle")
	}
	read := func(name string) []byte {
		t.Helper()
		f := filepath.Join(out, name)
		info, err := os.Stat(f)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("%s not private", name)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	data := read("xray.json")
	var r xray.Router
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("packet-up")) || bytes.Contains(data, []byte("secret2")) || r.Outbounds[0]["protocol"] != "blackhole" {
		t.Fatal("profile substitution or default outbound incorrect")
	}
	script := read("routing.lua")
	if !bytes.Contains(script, []byte("192.168.8.12")) || !bytes.Contains(script, []byte("skip.test")) || bytes.Contains(script, []byte("secret")) {
		t.Fatal("bad routing data")
	}
	cfg, err := config.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	nft := string(read(nftFileName))
	targets := proxyroute.Targets(cfg)
	scoped, ok := proxyroute.ClientFakeIPTarget(cfg, config.ClientRuleSources(cfg.EffectiveRules()), targets)
	if !ok {
		t.Fatal("missing client FakeIP listener")
	}
	for i, target := range append(targets, scoped) {
		in := r.Inbounds[i]
		if in["port"] != float64(target.Port) || in["tag"] != target.Inbound || in["listen"] != "127.0.0.1" || !strings.Contains(nft, fmt.Sprintf("tproxy ip to 127.0.0.1:%d ", target.Port)) {
			t.Fatalf("mismatched target %v", in)
		}
		settings := in["settings"].(map[string]any)
		if settings["network"] != "tcp,udp" || settings["followRedirect"] != true || in["streamSettings"].(map[string]any)["sockopt"].(map[string]any)["tproxy"] != "tproxy" {
			t.Fatal("not a TPROXY inbound")
		}
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != routerUCI {
		t.Fatal("UCI was modified")
	}
	if bin := os.Getenv("XRAY_BIN"); bin != "" {
		if output, err := exec.Command(bin, "run", "-test", "-config", filepath.Join(out, "xray.json")).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
	}
}
