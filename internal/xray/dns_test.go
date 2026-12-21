package xray

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
)

// A DNS listener uses the same port for TCP and UDP. Hold both until
// the core (or the local DNS proxy) is ready to bind its listeners.
func reserveDNS(t *testing.T) (net.Listener, net.PacketConn) {
	t.Helper()
	for attempt := 0; attempt < 20; attempt++ {
		ln := tcpListener(t)
		c, err := net.ListenPacket("udp4", ln.Addr().String())
		if err == nil {
			t.Cleanup(func() { c.Close() })
			return ln, c
		}
		ln.Close()
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatal(err)
		}
	}
	t.Fatal("no free TCP/UDP listener pair")
	return nil, nil
}

// Exercise the three zakop DNS paths in one stock process. The VLESS XHTTP
// server is another loopback inbound of that same process. Only packets
// reaching that inbound can get the second mock resolver's answer.
func TestCoreDNSIsolation(t *testing.T) {
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		t.Skip("set XRAY_BIN to run loopback integration")
	}
	testDNSIsolation(t, bin, "")
}

func TestCoreFakeDNSRestart(t *testing.T) {
	bin := os.Getenv("XRAY_ZAKOP_BIN")
	if bin == "" {
		t.Skip("set XRAY_ZAKOP_BIN to test cache persistence")
	}
	for _, mode := range []string{"stop", "crash"} {
		t.Run(mode, func(t *testing.T) { testDNSIsolation(t, bin, mode) })
	}
}

func testDNSIsolation(t *testing.T, bin, mode string) {
	dir := filepath.Join(t.TempDir(), "state")
	if mode != "" {
		t.Setenv("ZAKOP_XRAY_CACHE_DIR", dir)
	}
	realPort, proxiedPort := resolver(t, 1), resolver(t, 2)
	var reserved [3]net.PacketConn
	var tcp [3]net.Listener
	var ports [3]int
	for i := range reserved {
		tcp[i], reserved[i] = reserveDNS(t)
		ports[i] = tcp[i].Addr().(*net.TCPAddr).Port
	}
	server, socks, ipSocks, sink := tcpListener(t), tcpListener(t), tcpListener(t), tcpListener(t)
	port := server.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := sink.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("mapped"))
			c.Close()
		}
	}()

	p, err := importer.ParseProfile(fmt.Sprintf("vless://%s@127.0.0.1:%d?type=xhttp&mode=packet-up&path=%%2Ftest", uuid, port))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Main.CoreDNSFakeIP = reserved[0].LocalAddr().String()
	cfg.Main.CoreDNSRealDirect = reserved[1].LocalAddr().String()
	cfg.Main.CoreDNSRealProxy = reserved[2].LocalAddr().String()
	cfg.Main.RealDNSOutbound = "proxy"
	cfg.Outbounds = []config.Outbound{p.Outbound, p.Outbound}
	cfg.Outbounds[0].Tag = "proxy"
	cfg.Outbounds[1].Tag = "mapped"
	cfg.Clients = []config.Client{{IP: "192.168.8.10", Policy: "default"}, {IP: "192.168.8.11", Policy: "proxy", Outbound: "proxy"}, {IP: "192.168.8.12", Policy: "direct"}}
	cfg.ClientRules = []config.Rule{{Name: "scoped", ClientIP: "192.168.8.10", Enabled: true, Action: "proxy", DNSMode: "auto", Outbound: "proxy", DomainStartsWith: []string{"node."}}}
	cfg.Rules = []config.Rule{
		{Name: "excluded", Enabled: true, Action: "block", DNSMode: "auto", DomainContains: []string{"node"}, ExcludeDomainEndsWith: []string{".test"}},
		{Name: "selected", Enabled: true, Action: "proxy", DNSMode: "auto", Outbound: "mapped", DomainEquals: []string{"node.test"}},
		{Name: "fallback", Enabled: true, Action: "block", DNSMode: "auto", DomainStartsWith: []string{"node"}},
	}
	path := filepath.Join(t.TempDir(), "routing.lua")
	doc, script, err := BuildRouter(cfg, map[string]importer.Profile{"proxy": p, "mapped": p}, path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate transparent ingress with a SOCKS request carrying only the
	// destination IP. The route and metadata-only sniffing are unchanged.
	for i, ln := range []net.Listener{socks, ipSocks} {
		in := doc.Inbounds[i]
		in["port"], in["protocol"] = ln.Addr().(*net.TCPAddr).Port, "socks"
		delete(in, "settings")
		delete(in, "streamSettings")
	}
	if doc.Inbounds[2]["tag"] != "client-fakeip-in" {
		t.Fatal("missing client listener")
	}
	doc.Inbounds = append(doc.Inbounds[:2], doc.Inbounds[3:]...)
	for _, in := range doc.Inbounds[2:] {
		in["settings"].(object)["address"] = "127.0.0.1"
		in["settings"].(object)["port"] = realPort
	}
	doc.Inbounds = append(doc.Inbounds, object{"tag": "server", "protocol": "vless", "listen": "127.0.0.1", "port": port,
		"settings":       object{"decryption": "none", "clients": []object{{"id": uuid}}},
		"streamSettings": object{"network": "xhttp", "xhttpSettings": object{"mode": "packet-up", "path": "/test"}}})
	allow := []object{{"action": "allow", "network": "udp", "ip": []string{"127.0.0.1"}, "port": fmt.Sprintf("%d,%d", realPort, proxiedPort)}}
	for i, out := range doc.Outbounds {
		switch out["tag"] {
		case "zakop-real":
			out["settings"] = object{"finalRules": allow}
		case "mapped":
			doc.Outbounds[i] = object{"tag": "mapped", "protocol": "freedom", "settings": object{
				"redirect":   sink.Addr().String(),
				"finalRules": []object{{"action": "allow", "network": "tcp", "ip": []string{"127.0.0.1"}, "port": sink.Addr().(*net.TCPAddr).Port}},
			}}
		}
	}
	doc.Outbounds = append(doc.Outbounds, object{"tag": "after-proxy", "protocol": "freedom", "settings": object{"finalRules": allow, "redirect": fmt.Sprintf("127.0.0.1:%d", proxiedPort)}})
	// Exercise scoped policy with synthetic LAN addresses inside Xray's Lua VM.
	script = append(script, []byte(`
dns.server = 'after-proxy'
local function check(source, inbound, expected)
    local client = {String=function() return source end}
    local ctx = {GetSourceIPs=function() return {client} end}
    assert(HandleRoute(ctx, inbound, 1, 443, 1, "node.test") == expected)
end
check("192.168.8.10", "client-fakeip-in", "proxy")
check("192.168.8.11", "tproxy-0000-in", "proxy")
check("192.168.8.12", "tproxy-0000-in", "blocked")
check("192.168.8.13", "tproxy-0000-in", "mapped")
`)...)
	if err := os.WriteFile(path, script, 0600); err != nil {
		t.Fatal(err)
	}
	server.Close()
	socks.Close()
	ipSocks.Close()
	for i, c := range reserved {
		tcp[i].Close()
		c.Close()
	}
	stop := startTestCore(t, bin, doc)
	_, pool, _ := net.ParseCIDR("198.18.0.0/15")
	fake := queryA(t, ports[0])
	if !pool.Contains(fake) {
		t.Fatalf("expected FakeIP, got %v", fake)
	}
	for i, want := range []string{"192.0.2.1", "192.0.2.2", fake.String()} {
		if got := queryA(t, ports[(i+1)%3]).String(); got != want {
			t.Fatalf("path %d: got %s, want %s", i, got, want)
		}
	}
	if mode != "" {
		file := filepath.Join(dir, "198.18.0.0-15.json")
		if mode == "crash" {
			for end := time.Now().Add(4 * time.Second); time.Now().Before(end); {
				if _, err := os.Stat(file); err == nil {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
		}
		stop(mode == "stop")
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("missing private snapshot", err)
		}
		startTestCore(t, bin, doc)
		// Check readiness on the real path. Do not warm up the FakeDNS cache.
		queryA(t, ports[1])
	}
	assertMapped(t, socks.Addr().String(), fake)
	if mode != "" && !queryA(t, ports[0]).Equal(fake) {
		t.Fatal("FakeIP changed after restart")
	}
	// An ordinary IP must still follow the second port when FakeDNS is enabled.
	assertMapped(t, ipSocks.Addr().String(), net.IPv4(192, 0, 2, 55))
}

// Send only the destination IP, without a domain or SNI.
func assertMapped(t *testing.T, addr string, ip net.IP) {
	t.Helper()
	c, err := net.DialTimeout("tcp4", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(c, reply); err != nil || !bytes.Equal(reply, []byte{5, 0}) {
		t.Fatalf("SOCKS handshake: %x %v", reply, err)
	}
	req := append([]byte{5, 1, 0, 1}, ip.To4()...)
	if _, err := c.Write(append(req, 1, 187)); err != nil {
		t.Fatal(err)
	}
	reply = make([]byte, 10)
	if _, err := io.ReadFull(c, reply); err != nil || reply[1] != 0 || reply[3] != 1 {
		t.Fatalf("SOCKS connect: %x %v", reply, err)
	}
	buf := make([]byte, 6)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "mapped" {
		t.Fatalf("route for %s failed: %q %v", ip, buf, err)
	}
}

func resolver(t *testing.T, last byte) int {
	return resolverIP(t, net.IPv4(192, 0, 2, last))
}

func resolverIP(t *testing.T, ip net.IP) int {
	t.Helper()
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, peer, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 12 {
				continue
			}
			buf[2], buf[3], buf[7] = 0x81, 0x80, 1
			ans := append(buf[:n], 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 30, 0, 4)
			ans = append(ans, ip.To4()...)
			c.WriteTo(ans, peer)
		}
	}()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func queryA(t *testing.T, port int) net.IP {
	t.Helper()
	// Same A question for every path.
	query := []byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x04node\x04test\x00\x00\x01\x00\x01")
	c, err := net.Dial("udp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
		c.SetDeadline(time.Now().Add(300 * time.Millisecond))
		c.Write(query)
		buf := make([]byte, 512)
		n, err := c.Read(buf)
		if err != nil {
			time.Sleep(25 * time.Millisecond)
			continue
		}
		if n < len(query)+16 || !bytes.Equal(buf[:2], query[:2]) || buf[7] != 1 {
			t.Fatalf("bad response: %x", buf[:n])
		}
		return net.IP(buf[n-4 : n])
	}
	t.Fatalf("no response from local port %d", port)
	return nil
}

func startTestCore(t *testing.T, bin string, doc Router) func(bool) {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "xray.json")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	cmd := exec.Command(bin, "run", "-config", file)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func(graceful bool) {
		if stopped {
			return
		}
		stopped = true
		if graceful {
			cmd.Process.Signal(syscall.SIGTERM)
			timer := time.AfterFunc(4*time.Second, func() { cmd.Process.Kill() })
			defer timer.Stop()
		} else {
			cmd.Process.Kill()
		}
		if err := cmd.Wait(); err != nil && graceful {
			t.Errorf("shutdown: %v", err)
		}
	}
	t.Cleanup(func() {
		stop(false)
		if t.Failed() {
			t.Log(log.String())
		}
	})
	return stop
}
