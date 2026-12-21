package xray

import (
	"bytes"
	"strings"
	"testing"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
)

func TestGoogleSecureDNS(t *testing.T) {
	for protocol, port := range map[string]int{"https": 443, "tls": 853} {
		t.Run(protocol, func(t *testing.T) {
			cfg, err := config.Parse("config main 'main'\n option enabled '1'\n option dns_upstream_preset 'google'\n option real_dns_transport '" + protocol + "'\n")
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Main.DNSUpstream().Host != "dns.google" {
				t.Fatal("expected a hostname in the original preset")
			}
			cfg.Outbounds = []config.Outbound{{Enabled: true, Tag: "edge", Server: "127.0.0.1", Port: 12345, Type: "trojan", Password: "secret"}}
			r, _, err := BuildRouter(cfg, nil, "/tmp/routing.lua")
			if err != nil {
				t.Fatal(err)
			}
			in, out := 0, 0
			for _, entry := range r.Inbounds {
				switch entry["tag"] {
				case "dns-real-direct-in", "dns-real-proxy-in":
					in++
					s := entry["settings"].(object)
					if s["address"] != "8.8.8.8" || s["port"] != port {
						t.Errorf("unexpected DNS target: %v", s)
					}
				}
			}
			for _, entry := range r.Outbounds {
				switch entry["tag"] {
				case "zakop-bootstrap":
					t.Fatal("Google preset should not require bootstrap")
				case "zakop-real", "zakop-secure-proxy":
					out++
					if protocol == "https" {
						if entry["settings"].(object)["url"] != "https://dns.google/dns-query" {
							t.Error("lost DoH URL")
						}
					} else if entry["streamSettings"].(object)["tlsSettings"].(object)["serverName"] != "dns.google" {
						t.Error("lost TLS server name")
					}
				}
			}
			if in != 2 || out != 2 {
				t.Fatal("expected direct and proxy DNS paths")
			}
		})
	}
}

func TestRejectIncompatibleRouter(t *testing.T) {
	for name, modify := range map[string]func(*config.Config){
		"doh URL as host": func(c *config.Config) {
			c.Main.RealDNSTransport = "https"
			c.Main.DNSUpstreamPreset = "custom"
			c.Main.RealDNSServer = "https://resolver.test/dns-query"
		},
		"ipv6 upstream": func(c *config.Config) {
			c.Main.RealDNSTransport = "https"
			c.Main.DNSUpstreamPreset = "custom"
			c.Main.RealDNSServer = "[2001:db8::1]:443"
		},
		"plain DNS hostname": func(c *config.Config) {
			c.Main.RealDNSTransport = "udp"
			c.Main.DNSUpstreamPreset = "custom"
			c.Main.RealDNSServer = "resolver.test"
		},
		"https": func(c *config.Config) {
			c.Main.RealDNSTransport = "https"
			c.Main.DNSUpstreamPreset = "custom"
			c.Main.RealDNSServerName = "bad@host"
		},
		"remote":   func(c *config.Config) { c.Main.CoreDNSFakeIP = "0.0.0.0:12345" },
		"overlap":  func(c *config.Config) { c.Main.TProxyPort = 15353 },
		"alias":    func(c *config.Config) { c.Outbounds[0].Tag = "zakop-real" },
		"disabled": func(c *config.Config) { c.Main.Enabled = false },
		"ipv6":     func(c *config.Config) { c.Main.FakeIPRange = "fd00::/64" },
		"missing fakeip": func(c *config.Config) {
			c.Main.FakeIPEnabled = false
			c.Rules = []config.Rule{{Name: "site", Enabled: true, Action: "proxy", Outbound: "edge", DNSMode: "auto", DomainEquals: []string{"site.test"}}}
		},
		"pool port collision": func(c *config.Config) {
			c.Main.PoolController = "127.0.0.1:16000"
			c.Outbounds = append(c.Outbounds, c.Outbounds[0])
			c.Outbounds[1].Tag = "edge2"
			c.OutboundPools = []config.OutboundPool{{Tag: "pool", CheckInterval: 30, CheckURL: "https://site.test", Outbounds: []string{"edge", "edge2"}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Outbounds = []config.Outbound{{Enabled: true, Tag: "edge", Server: "127.0.0.1", Port: 12345, Type: "trojan", Password: "secret"}}
			modify(&cfg)
			if _, _, err := BuildRouter(cfg, nil, "/tmp/routing.lua"); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestIsolateIncompatibleNodes(t *testing.T) {
	cfg := config.Defaults()
	cfg.Outbounds = []config.Outbound{
		{Enabled: true, Tag: "bad", Server: "127.0.0.1", Port: 443, Type: "hysteria2", Password: "hidden", Insecure: true},
		{Enabled: true, Tag: "good", Server: "127.0.0.1", Port: 443, Type: "trojan", Password: "good"},
		{Enabled: true, Tag: "unused", Server: "127.0.0.1", Port: 443, Type: "trojan", Password: "unused-secret"},
		{Enabled: true, Tag: "broken", Type: "tuic"},
	}
	cfg.Rules = []config.Rule{
		{Name: "proxy", Enabled: true, Action: "proxy", Outbound: "good", DNSMode: "auto", DomainEquals: []string{"good.test"}},
		{Name: "legacy", Enabled: true, Action: "proxy", Outbound: "bad", DNSMode: "auto", DomainEquals: []string{"bad.test"}},
		{Name: "inactive", Enabled: false, Action: "proxy", Outbound: "unused", DNSMode: "auto", DomainEquals: []string{"inactive.test"}},
	}
	r, script, err := BuildRouter(cfg, nil, "/tmp/routing.lua")
	if err != nil {
		t.Fatal(err)
	}
	for i, protocol := range []string{"blackhole", "trojan", "blackhole", "blackhole"} {
		if r.Outbounds[i+1]["tag"] != cfg.Outbounds[i].Tag || r.Outbounds[i+1]["protocol"] != protocol ||
			r.Inbounds[i]["port"] != cfg.Main.TProxyPort+i {
			t.Fatalf("changed target or port at index %d", i)
		}
	}
	if strings.Join(r.BlockedProfiles, ",") != "bad" || !strings.Contains(string(script), `tag="bad"`) {
		t.Fatal("incompatible reference must keep its own blocked tag")
	}
	if _, _, err := BuildRouter(cfg, map[string]importer.Profile{"unused": importer.StoredProfile(cfg.Outbounds[0])}, "/tmp/routing.lua"); err == nil {
		t.Fatal("must not hide an invalid explicit preview")
	}
	cfg.Main.RealDNSMode, cfg.Main.RealDNSOutbound = "proxy", "bad"
	if _, _, err := BuildRouter(cfg, nil, "/tmp/routing.lua"); err == nil || !strings.Contains(err.Error(), "bad") || strings.Contains(err.Error(), "hidden") {
		t.Fatalf("must reject broken mandatory DNS without exposing secrets: %v", err)
	}
}

func TestRuntimeTargets(t *testing.T) {
	cfg := config.Defaults()
	for _, tag := range []string{"first", "forced", "simple", "dns", "member1", "member2"} {
		cfg.Outbounds = append(cfg.Outbounds, config.Outbound{Tag: tag, Enabled: true, Type: "trojan", Server: "127.0.0.1", Port: 443, Password: "test"})
	}
	cfg.Main.RealDNSMode, cfg.Main.RealDNSOutbound = "proxy", "dns"
	cfg.Clients = []config.Client{{IP: "192.168.8.25", Policy: "proxy", Outbound: "forced"}}
	cfg.Main.SimpleRule = config.Rule{Action: "proxy", Outbound: "simple", DomainEquals: []string{"example.test"}}
	cfg.OutboundPools = []config.OutboundPool{{Tag: "pool", CheckURL: "https://example.test", CheckInterval: 30, Outbounds: []string{"member1", "member2"}}}
	for _, mode := range []string{"global", "simple"} {
		cfg.Main.RoutingMode = mode
		r, _, err := BuildRouter(cfg, nil, "/tmp/routing.lua")
		if err != nil {
			t.Fatal(err)
		}
		for i, o := range cfg.Outbounds {
			want := "trojan"
			if (mode == "simple" && o.Tag == "first") || (mode == "global" && o.Tag == "simple") {
				want = "blackhole"
			}
			if r.Outbounds[i+1]["protocol"] != want {
				t.Errorf("%s: wrong target for %s", mode, o.Tag)
			}
		}
	}
}

func TestNoImplicitProxyOrOverrides(t *testing.T) {
	cfg := config.Defaults()
	if _, _, err := BuildRouter(cfg, map[string]importer.Profile{"missing": {}}, "/tmp/routing.lua"); err == nil {
		t.Fatal("unknown tag accepted")
	}
	r, script, err := BuildRouter(cfg, nil, "/tmp/routing.lua")
	if err != nil {
		t.Fatal(err)
	}
	if r.Outbounds[0]["protocol"] != "blackhole" || !strings.Contains(string(script), `["dns-real-proxy-in"]="blocked"`) {
		t.Fatal("missing proxy must not fall through to direct")
	}
}

func TestLuaLiteral(t *testing.T) {
	var b bytes.Buffer
	literal(&b, "a\"\\b\n\x001")
	if b.String() != `"a\"\\b\010\0001"` {
		t.Errorf("unexpected Lua quoting: %s", b.String())
	}
}
