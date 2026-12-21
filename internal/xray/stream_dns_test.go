package xray

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/dnsproxy"
)

func tcpListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// Two servers give distinguishable answers. The second can be reached only
// after the VLESS inbound redirects the proxied connection to its port.
func streamResolver(t *testing.T, tlsConfig *tls.Config, last byte) int {
	t.Helper()
	ln := tcpListener(t)
	if tlsConfig != nil {
		ln = tls.NewListener(ln, tlsConfig)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			answerStream(c, last)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func answerStream(c net.Conn, last byte) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	var size uint16
	if binary.Read(c, binary.BigEndian, &size) != nil || size < 12 {
		return
	}
	if tc, ok := c.(*tls.Conn); ok && tc.ConnectionState().ServerName != "example.com" {
		return
	}
	packet := make([]byte, size)
	if _, err := io.ReadFull(c, packet); err != nil {
		return
	}
	packet[2], packet[3], packet[7] = 0x81, 0x80, 1
	packet = append(packet, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 30, 0, 4, 192, 0, 2, last)
	c.Write(binary.BigEndian.AppendUint16(nil, uint16(len(packet))))
	c.Write(packet)
}

func dohResolver(t *testing.T, last byte) int {
	t.Helper()
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		packet, err := io.ReadAll(r.Body)
		if err != nil || len(packet) < 12 || binary.BigEndian.Uint16(packet) != 0 || r.URL.RequestURI() != "/custom/dns?test=1" || r.TLS.ServerName != "example.com" || r.Method != "POST" || r.Header.Get("Content-Type") != "application/dns-message" {
			http.Error(w, "invalid query", 400)
			return
		}
		packet[2], packet[3], packet[7] = 0x81, 0x80, 1
		packet = append(packet, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 30, 0, 4, 192, 0, 2, last)
		w.Header().Set("Content-Type", "application/dns-message")
		w.Write(packet)
	}))
	t.Cleanup(s.Close)
	return s.Listener.Addr().(*net.TCPAddr).Port
}

func TestCoreStreamDNS(t *testing.T) {
	if os.Getenv("XRAY_BIN") == "" {
		t.Skip("set XRAY_BIN to run loopback integration")
	}
	for _, name := range []string{"tcp", "tls", "https", "https-pool", "tls-host", "https-host", "https-pool-host"} {
		t.Run(name, func(t *testing.T) {
			bin := os.Getenv("XRAY_BIN")
			protocol, _, _ := strings.Cut(name, "-")
			pool := strings.Contains(name, "-pool")
			named := strings.HasSuffix(name, "-host")
			dir := t.TempDir()
			var tlsConfig *tls.Config
			if protocol == "https" {
				bin = os.Getenv("XRAY_ZAKOP_BIN")
				if bin == "" {
					t.Skip("set XRAY_ZAKOP_BIN for DoH")
				}
			}
			if protocol != "tcp" {
				// Reuse Go's localhost test certificate, trusted only in the child.
				s := httptest.NewTLSServer(nil)
				cert := s.TLS.Certificates[0]
				s.Close()
				tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
				ca := filepath.Join(dir, "ca.pem")
				if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SSL_CERT_FILE", ca)
			}
			var direct, via int
			if protocol == "https" {
				direct, via = dohResolver(t, 1), dohResolver(t, 2)
			} else {
				direct, via = streamResolver(t, tlsConfig, 1), streamResolver(t, tlsConfig, 2)
			}
			server, a, b := tcpListener(t), tcpListener(t), tcpListener(t)
			local, localUDP := reserveDNS(t)
			cfg := config.Defaults()
			cfg.Main.DNSUpstreamPreset = "custom"
			cfg.Main.RealDNSTransport = protocol
			cfg.Main.RealDNSServerName = "example.com"
			cfg.Main.RealDNSPath = "/custom/dns?test=1"
			cfg.Main.RealDNSServerPort = direct
			cfg.Main.DNSListen = local.Addr().String()
			cfg.Main.CoreDNSRealDirect = a.Addr().String()
			cfg.Main.CoreDNSRealProxy = b.Addr().String()
			cfg.Main.FakeIPEnabled = named
			var fake net.Listener
			var fakeUDP net.PacketConn
			if named {
				cfg.Main.RealDNSServer = "node.test"
				fake, fakeUDP = reserveDNS(t)
				cfg.Main.CoreDNSFakeIP = fake.Addr().String()
			}
			cfg.Outbounds = []config.Outbound{{Enabled: true, Tag: "proxy", Type: "vless", Server: "127.0.0.1", Port: server.Addr().(*net.TCPAddr).Port, UUID: uuid}}
			cfg.Main.RealDNSMode, cfg.Main.RealDNSOutbound = "proxy", "proxy"
			if pool {
				cfg.Main.PoolController = fmt.Sprintf("127.0.0.1:%d", poolPorts(t))
				cfg.Main.RealDNSOutbound = "preferred"
				other := cfg.Outbounds[0]
				other.Tag, other.Port = "other", 1
				cfg.Outbounds = append(cfg.Outbounds, other)
				cfg.OutboundPools = []config.OutboundPool{{Tag: "preferred", Outbounds: []string{"other", "proxy"}, CheckURL: "http://probe.invalid/", CheckInterval: 30}}
			}
			path := filepath.Join(dir, "routing.lua")
			doc, script, err := BuildRouter(cfg, nil, path)
			if err != nil {
				t.Fatal(err)
			}
			// Remove the privileged TPROXY listener. All DNS is loopback-only.
			doc.Inbounds = doc.Inbounds[len(cfg.ProxyTargetTags()):]
			if named {
				// Replace only the bootstrap resolver. The DNS tunnel must use
				// the generated hostname and the HTTPS/DoT identity stays distinct.
				bootstrap := doc.DNS["servers"].([]object)[1]
				bootstrap["address"] = "127.0.0.1"
				bootstrap["port"] = resolverIP(t, net.IPv4(127, 0, 0, 1))
				delete(bootstrap, "unexpectedIPs")
				fake.Close()
				fakeUDP.Close()
			} else {
				for _, in := range doc.Inbounds {
					in["settings"].(object)["address"] = "127.0.0.1"
				}
			}
			doc.Inbounds = append(doc.Inbounds, object{"tag": "server", "protocol": "vless", "listen": "127.0.0.1", "port": server.Addr().(*net.TCPAddr).Port,
				"settings": object{"decryption": "none", "clients": []object{{"id": uuid}}}})
			allow := []object{{"action": "allow", "network": "tcp", "ip": []string{"127.0.0.1"}, "port": fmt.Sprintf("%d,%d", direct, via)}}
			for _, out := range doc.Outbounds {
				if out["tag"] == "zakop-bootstrap" {
					out["settings"] = object{"finalRules": []object{{"action": "allow", "network": "udp", "ip": []string{"127.0.0.1"}}}}
				}
				if protocol == "tls" && (out["tag"] == "zakop-real" || out["tag"] == "zakop-secure-proxy") {
					out["streamSettings"].(object)["tlsSettings"].(object)["useSystemCA"] = true
				}
				if protocol != "https" && out["tag"] == "zakop-real" {
					out["settings"] = object{"finalRules": allow}
				}
			}
			doc.Outbounds = append(doc.Outbounds, object{"tag": "after-proxy", "protocol": "freedom", "settings": object{"finalRules": allow, "redirect": fmt.Sprintf("127.0.0.1:%d", via)}})
			script = append(script, []byte("\ndns.server = 'after-proxy'\n")...)
			if err := os.WriteFile(path, script, 0600); err != nil {
				t.Fatal(err)
			}
			server.Close()
			a.Close()
			b.Close()
			local.Close()
			localUDP.Close()

			startTestCore(t, bin, doc)
			if named {
				_, subnet, _ := net.ParseCIDR(cfg.Main.FakeIPRange)
				if addr := queryA(t, fake.Addr().(*net.TCPAddr).Port); !subnet.Contains(addr) {
					t.Fatalf("bootstrap overrode FakeDNS: %v", addr)
				}
			}
			if pool {
				manager, err := NewPoolManager(cfg, bin, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := manager.API.Select(context.Background(), "preferred", "proxy"); err != nil {
					t.Fatal(err)
				}
			}
			for i, mode := range []string{"direct", "proxy"} {
				cfg.Main.RealDNSMode = mode
				p := dnsproxy.New(cfg)
				p.RealUpstreamTCP = true
				ctx, stop := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- p.Run(ctx) }()
				func() {
					defer func() {
						stop()
						if err := <-done; err != nil {
							t.Error(err)
						}
					}()
					ready, cancel := context.WithTimeout(ctx, 4*time.Second)
					defer cancel()
					if err := dnsproxy.WaitReady(ready, p.Listen); err != nil {
						t.Fatal(err)
					}
					if got := queryA(t, local.Addr().(*net.TCPAddr).Port); got.String() != fmt.Sprintf("192.0.2.%d", i+1) {
						t.Fatalf("%s returned %s", mode, got)
					}
				}()
			}
		})
	}
}
