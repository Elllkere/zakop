package xray

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elllkere/zakop/internal/config"
)

func testGroup(t *testing.T) config.Outbound {
	t.Helper()
	data, err := os.ReadFile("testdata/happ.json")
	if err != nil {
		t.Fatal(err)
	}
	nodes, warning, err := ParseSubscription(base64.StdEncoding.EncodeToString(data))
	if err != nil || len(nodes) != 1 || warning != "" {
		t.Fatal(err, warning)
	}
	o := nodes[0].Outbound
	o.Tag = "auto"
	if err := ValidateProfile(o); err != nil || o.Type != "balancer" || strings.Contains(o.XrayProfile, "freedom") {
		t.Fatal(err)
	}
	return o
}

func TestHappBalancer(t *testing.T) {
	o := testGroup(t)
	other := o
	other.Tag = "other"
	data, err := HTTPClients([]config.Outbound{o, other}, []int{12345, 12346})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Outbounds []nativeOutbound
		Routing   struct {
			Balancers []balancerSpec
			Rules     []struct{ BalancerTag string }
		}
		BurstObservatory burstConfig
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Outbounds) != 5 || len(doc.Routing.Balancers) != 2 || len(doc.BurstObservatory.Subjects) != 2 {
		t.Fatal("missing groups")
	}
	for i, b := range doc.Routing.Balancers {
		selected := doc.Outbounds[1+2*i]
		if b.Tag != doc.Routing.Rules[i].BalancerTag || len(b.Selector) != 1 || b.Selector[0] != selected.Tag || b.Fallback != doc.Outbounds[2+2*i].Tag || doc.BurstObservatory.Subjects[i] != selected.Tag || selected.Settings.Address != "a.test" || b.Strategy.Settings.MaxRTT != "2s" {
			t.Fatal("invalid group selection")
		}
	}
	if doc.Routing.Balancers[0].Selector[0] == doc.Routing.Balancers[1].Selector[0] || !strings.Contains(string(data), "maxConcurrency") || !strings.Contains(string(data), "fragment") {
		t.Fatal("selector collision or lost transport")
	}
	if bin := os.Getenv("XRAY_ZAKOP_BIN"); bin != "" {
		file := filepath.Join(t.TempDir(), "client.json")
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(bin, "run", "-test", "-config", file).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
}

func TestUnsupportedSubscriptions(t *testing.T) {
	original := testGroup(t)
	for _, tc := range [][3]string{
		{`"fallbackTag":"backup"`, `"fallbackTag":"missing"`, "fallbackTag"},
		{`"selector":["eu"]`, `"selector":["none"]`, "selector"},
		{"maxConcurrency", "newOption", "newOption"},
		{"leastLoad", "unknown", "strategy"},
		{`"protocol":"trojan"`, `"protocol":"freedom"`, "proxy"},
		{`"security":"tls"`, `"sockopt":{"dialerProxy":"direct"}`, "sockopt"},
	} {
		o := original
		o.XrayProfile = strings.Replace(o.XrayProfile, tc[0], tc[1], 1)
		if err := ValidateProfile(o); err == nil || !strings.Contains(err.Error(), tc[2]) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%v: %v", tc, err)
		}
	}
	for _, raw := range []string{"vless://id@120:443#Auto", hy2 + "&quicParams=" + url.QueryEscape(`{"unexpected":"secret"}`), vless + "type=xhttp&extra=" + url.QueryEscape(`{"xmux":{"newOption":2}}`)} {
		nodes, _, err := ParseSubscription(raw)
		if err != nil || len(nodes) != 1 || ValidateProfile(nodes[0].Outbound) == nil || strings.Contains(ImportReport(nodes, ""), "secret") {
			t.Fatalf("unsupported profile lost or active: %v", err)
		}
	}
	node, err := ParseNode(hy2 + "&quicParams=" + url.QueryEscape(`{"congestion":"bbr"}`))
	if err != nil || !strings.Contains(node.Outbound.Xray.FinalMask, "bbr") {
		t.Fatal(err)
	}
}

func TestCoreLeastLoad(t *testing.T) {
	t.Run("proxyFallback", func(t *testing.T) { checkLeastLoad(t, false) })
	t.Run("blockedFallback", func(t *testing.T) { checkLeastLoad(t, true) })
}

func checkLeastLoad(t *testing.T, block bool) {
	bin := os.Getenv("XRAY_ZAKOP_BIN")
	if bin == "" {
		t.Skip("set XRAY_ZAKOP_BIN")
	}
	cfg := config.Defaults()
	cfg.Main.RoutingMode = "global"
	cfg.Main.FakeIPEnabled = false
	cfg.Outbounds = []config.Outbound{testGroup(t)}
	if block {
		var group groupProfile
		if err := json.Unmarshal([]byte(cfg.Outbounds[0].XrayProfile), &group); err != nil {
			t.Fatal(err)
		}
		group.Outbounds[1] = json.RawMessage(`{"protocol":"blackhole","tag":"backup"}`)
		cfg.Outbounds[0].XrayProfile = compact(group)
	}
	path := filepath.Join(t.TempDir(), "routing.lua")
	doc, script, err := BuildRouter(cfg, nil, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, script, 0600); err != nil {
		t.Fatal(err)
	}
	ln := tcpListener(t)
	doc.Inbounds = []object{{"tag": doc.Inbounds[0]["tag"], "protocol": "tunnel", "listen": "127.0.0.1", "port": ln.Addr().(*net.TCPAddr).Port, "settings": object{"network": "tcp", "address": "192.0.2.10", "port": 80}}}
	doc.Burst.Ping.Destination = "http://probe.invalid/health"
	doc.Burst.Ping.Timeout = "10s"
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	checking := make(chan struct{})
	started := sync.OnceFunc(func() { close(checking) })
	for i, name := range []string{"primary", "backup"} {
		if block && i == 1 {
			break
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				started()
				<-gate
				w.WriteHeader(204)
				return
			}
			io.WriteString(w, name)
		}))
		defer server.Close()
		doc.Outbounds[i+1] = object{"tag": doc.Outbounds[i+1]["tag"], "protocol": "freedom", "settings": object{"redirect": server.Listener.Addr().String(), "finalRules": []object{{"action": "allow", "ip": []string{"127.0.0.1"}, "port": server.Listener.Addr().(*net.TCPAddr).Port}}}}
	}
	defer release()
	ln.Close()
	startTestCore(t, bin, doc)
	client := http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	wants := []string{"backup", "primary"}
	if block {
		select {
		case <-checking:
		case <-time.After(4 * time.Second):
			t.Fatal("no health probe")
		}
		if resp, err := client.Get("http://" + ln.Addr().String() + "/"); err == nil {
			resp.Body.Close()
			t.Fatal("request succeeded before the proxy was healthy")
		}
		release()
		wants = wants[1:]
	}
	for _, want := range wants {
		deadline := time.Now().Add(4 * time.Second)
		var got string
		for time.Now().Before(deadline) {
			resp, err := client.Get("http://" + ln.Addr().String() + "/")
			if err == nil {
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				got = string(body)
			} else {
				got = fmt.Sprint(err)
			}
			if got == want {
				break
			}
			time.Sleep(40 * time.Millisecond)
		}
		if got != want {
			t.Fatalf("got %s, expected %s", got, want)
		}
		release()
	}
}

// Send a real request through both sides of VLESS/XHTTP. Use a packet range
// so the fragment mask applies to this local plaintext test transport too.
func TestCoreXHTTPFragment(t *testing.T) {
	t.Run("standard", func(t *testing.T) { checkXHTTP(t, false) })
	t.Run("split", func(t *testing.T) { checkXHTTP(t, true) })
}
func checkXHTTP(t *testing.T, split bool) {
	bin := os.Getenv("XRAY_ZAKOP_BIN")
	if bin == "" {
		t.Skip("set XRAY_ZAKOP_BIN")
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "via-xhttp") }))
	defer target.Close()
	backend, front := tcpListener(t), tcpListener(t)
	port := backend.Addr().(*net.TCPAddr).Port
	dest := target.Listener.Addr().(*net.TCPAddr).Port
	extra := `{"xmux":{"maxConcurrency":"4-8","hMaxRequestTimes":"10-20"}}`
	received := make(chan struct{}, 1)
	if split {
		// Forward a distinct download port to the same XHTTP session.
		down := tcpListener(t)
		extra = fmt.Sprintf(`{"xmux":{"maxConcurrency":"4-8"},"downloadSettings":{"address":"127.0.0.1","port":%d,"network":"xhttp","xhttpSettings":{"path":"/x","xmux":{"maxConcurrency":2}}}}`, down.Addr().(*net.TCPAddr).Port)
		go func() {
			for {
				conn, err := down.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					up, err := net.DialTimeout("tcp", backend.Addr().String(), time.Second)
					if err != nil {
						return
					}
					defer up.Close()
					go io.Copy(up, conn)
					if n, _ := io.CopyN(conn, up, 1); n > 0 {
						select {
						case received <- struct{}{}:
						default:
						}
						io.Copy(conn, up)
					}
				}()
			}
		}()
	}
	raw := fmt.Sprintf("vless://%s@127.0.0.1:%d?type=xhttp&mode=packet-up&path=/x&extra=%s&fm=%s", uuid, port, url.QueryEscape(extra), url.QueryEscape(strings.Replace(fragment, "tlshello", "1-3", 1)))
	node, err := ParseNode(raw)
	if err != nil {
		t.Fatal(err)
	}
	client, err := HTTPClients([]config.Outbound{node.Outbound}, []int{front.Addr().(*net.TCPAddr).Port})
	if err != nil {
		t.Fatal(err)
	}
	var doc Router
	if err := json.Unmarshal(client, &doc); err != nil {
		t.Fatal(err)
	}
	server := Router{Log: object{"loglevel": "warning"}, Inbounds: []object{{"listen": "127.0.0.1", "port": port, "protocol": "vless", "settings": object{"decryption": "none", "clients": []object{{"id": uuid}}}, "streamSettings": object{"network": "xhttp", "xhttpSettings": object{"mode": "packet-up", "path": "/x"}}}}, Outbounds: []object{{"protocol": "freedom", "settings": object{"redirect": target.Listener.Addr().String(), "finalRules": []object{{"action": "allow", "ip": []string{"127.0.0.1"}, "port": dest}}}}}}
	backend.Close()
	startTestCore(t, bin, server)
	front.Close()
	startTestCore(t, bin, doc)
	proxy, _ := url.Parse("http://" + front.Addr().String())
	c := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}}
	var result string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		resp, err := c.Get("http://local.invalid/")
		if err == nil {
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			result = string(data)
			if result == "via-xhttp" {
				if split {
					select {
					case <-received:
					case <-time.After(time.Second):
						t.Fatal("no data through downloadSettings port")
					}
				}
				return
			}
		} else {
			result = err.Error()
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no response through XHTTP: %q", result)
}

func TestGroupIsolation(t *testing.T) {
	a := testGroup(t)
	a.XrayProfile = strings.Replace(a.XrayProfile, `"selector":["eu"]`, `"selector":"eu"`, 1)
	a.XrayProfile = strings.Replace(a.XrayProfile, `"expected":1`, `"expected":1,"costs":[{"regexp":true,"match":"^eu","value":2}]`, 1)
	b := a
	b.Tag = "other"
	b.XrayProfile = strings.Replace(b.XrayProfile, `"interval":"1m"`, `"interval":"2m"`, 1)
	cfg := config.Defaults()
	cfg.Outbounds = []config.Outbound{a, b}
	cfg.Main.RealDNSMode = "proxy"
	cfg.Main.RealDNSOutbound = a.Tag
	cfg.Main.RealDNSTransport = "https"
	cfg.Main.RealDNSServerName = "example.test"
	cfg.Clients = []config.Client{{IP: "192.168.1.10", Policy: "proxy", Outbound: b.Tag}}
	doc, lua, err := BuildRouter(cfg, nil, "/tmp/routing.lua")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.BlockedProfiles) != 0 || doc.Burst.Ping.Interval != "1m" || len(doc.Burst.Subjects) != 2 || len(doc.Routing["balancers"].([]object)) != 2 {
		t.Fatal("both groups must use the first active pingConfig")
	}
	warnings := Compatibility(cfg.Outbounds, cfg)
	if len(warnings) != 1 || warnings[b.Tag] != (ProbeWarning{SharedWith: a.Tag}) || doc.ProbeWarnings[b.Tag].SharedWith != a.Tag {
		t.Fatalf("missing shared probe notice: %v", warnings)
	}
	if !strings.Contains(cfg.Outbounds[1].XrayProfile, `"interval":"2m"`) {
		t.Fatal("overwrote the subscription")
	}
	cfg.Main.RealDNSMode = "direct"
	onlyB, _, err := BuildRouter(cfg, nil, "/tmp/routing.lua")
	if err != nil || onlyB.Burst.Ping.Interval != "2m" || len(onlyB.Burst.Subjects) != 1 || len(Compatibility(cfg.Outbounds, cfg)) != 0 {
		t.Fatal("inactive group supplied probes", err)
	}
	if !strings.Contains(string(lua), `["dns-pool-in"]="auto"`) || !strings.Contains(compact(doc.Routing), `"value":2`) {
		t.Fatal("missing secure DNS route or translated costs")
	}
}

func TestImportDiagnostics(t *testing.T) {
	nodes, warning, err := ParseSubscription(vless + "futureOption=secret\nvmess://hidden")
	if err != nil || len(nodes) != 2 || nodes[0].Ignored != "futureOption" || !strings.Contains(warning, "futureOption") || strings.Contains(warning, "secret") || nodes[1].Outbound.Server != "" || ValidateProfile(nodes[1].Outbound) == nil {
		t.Fatal("missing or unsafe diagnostics", err)
	}
}

func TestGroupDownloadSettings(t *testing.T) {
	o := testGroup(t)
	down := `{"address":"down.example.test","port":9443,"method":"splithttp","security":"tls","tlsSettings":{"serverName":"cdn.example.test"},"splithttpSettings":{"path":"/download","xmux":{"maxConcurrency":3}}}`
	o.XrayProfile = strings.Replace(o.XrayProfile, `"xmux":`, `"downloadSettings":`+down+`,"xmux":`, 1)
	data, err := HTTPClients([]config.Outbound{o}, []int{12345})
	if err != nil {
		t.Fatal(err)
	}
	var doc Router
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	stream := doc.Outbounds[1]["streamSettings"].(object)
	recv := stream["xhttpSettings"].(object)["extra"].(object)["downloadSettings"].(object)
	if recv["network"] != "xhttp" || recv["address"] != "down.example.test" || recv["port"] != float64(9443) || recv["tlsSettings"].(object)["serverName"] != "cdn.example.test" || !strings.Contains(compact(recv), `"maxConcurrency":3`) {
		t.Fatal("lost download settings")
	}
	for _, tc := range []struct{ extra, mode, reason string }{
		{`"sockopt":{"interface":"lo"}`, "auto", "sockopt"},
		{`"security":"tls","tlsSettings":{"certificates":[]}`, "auto", "certificates"},
		{`"security":"tls","tlsSettings":{"allowInsecure":true}`, "auto", "allowInsecure"},
		{`"xhttpSettings":{"downloadSettings":{}}`, "auto", "recursive"},
		{`"xhttpSettings":{"extra":{"xmux":{"bad":1}}}`, "auto", "bad"},
		{`"xhttpSettings":{}`, "stream-one", "stream-one"},
		{`"method":"tcp"`, "auto", "conflicting"},
	} {
		extra := `{"downloadSettings":{"address":"down.test","port":443,"network":"xhttp",` + tc.extra + `}}`
		_, err := ParseNode("vless://" + uuid + "@test.example:443?type=xhttp&mode=" + tc.mode + "&extra=" + url.QueryEscape(extra))
		if err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("expected %s, got %v", tc.reason, err)
		}
	}
}

func TestConnectivity(t *testing.T) {
	o := testGroup(t)
	for _, addr := range []string{"https://check.example.test/ping", "http://127.0.0.1/private"} {
		node := o
		node.XrayProfile = strings.Replace(o.XrayProfile, `"sampling":2`, `"sampling":2,"connectivity":"`+addr+`"`, 1)
		nodes := []config.Outbound{node}
		data, err := HTTPClients(nodes, []int{12345})
		if err != nil {
			t.Fatal(err)
		}
		notes := Compatibility(nodes, config.Config{})
		if strings.Contains(addr, "private") {
			if notes[o.Tag] != (ProbeWarning{ConnectivityIgnored: true}) || strings.Contains(string(data), "private") || !strings.Contains(string(data), "generate_204") {
				t.Fatal("unsafe direct URL or missing warning", notes)
			}
		} else if len(notes) != 0 || !strings.Contains(string(data), addr) {
			t.Fatal("lost connectivity probe", notes)
		}
	}
	if !samePing(pingConfig{}, pingConfig{Timeout: "5000ms", Method: "HEAD", Interval: "60s", Sampling: 10}) {
		t.Error("equivalent defaults should not warn")
	}
}

// Bypass the converter deliberately. Even when DNS points at loopback, the
// bundled core must skip the direct check and record the proxy failure.
func TestCoreConnectivityGuard(t *testing.T) {
	bin := os.Getenv("XRAY_ZAKOP_BIN")
	if bin == "" {
		t.Skip("set XRAY_ZAKOP_BIN")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("direct request reached loopback") }))
	defer srv.Close()
	ln := tcpListener(t)
	ln.Close()
	data, err := HTTPClients([]config.Outbound{testGroup(t)}, []int{ln.Addr().(*net.TCPAddr).Port})
	if err != nil {
		t.Fatal(err)
	}
	var doc Router
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "probe.log")
	doc.Log = object{"loglevel": "warning", "error": log}
	doc.Burst.Ping.Connectivity = strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	doc.Burst.Ping.Timeout = "500ms"
	doc.Outbounds[1] = object{"tag": doc.Outbounds[1]["tag"], "protocol": "blackhole"}
	stop := startTestCore(t, bin, doc)
	defer stop(false)
	var content []byte
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		content, _ = os.ReadFile(log)
		if strings.Contains(string(content), "skipping direct connectivity check") {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("no blocked direct probe in log: %s", content)
}

func TestNativeBlockedFallback(t *testing.T) {
	o := testGroup(t)
	var group groupProfile
	if err := json.Unmarshal([]byte(o.XrayProfile), &group); err != nil {
		t.Fatal(err)
	}
	group.Outbounds[1] = json.RawMessage(`{"protocol":"blackhole","tag":"backup","settings":{"response":{"type":"none"}}}`)
	group.Balancer = json.RawMessage(strings.Replace(string(group.Balancer), `"expected":1`, `"tolerance":2.5,"expected":-1`, 1))
	o.XrayProfile = compact(group)
	data, err := HTTPClients([]config.Outbound{o}, []int{12440})
	if err != nil {
		t.Fatal(err)
	}
	var doc Router
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	b := doc.Routing["balancers"].([]any)[0].(object)
	if b["fallbackTag"] != "blocked" || doc.Outbounds[0]["protocol"] != "blackhole" || len(doc.Outbounds) != 2 || len(doc.Burst.Subjects) != 1 || len(b["selector"].([]any)) != 1 {
		t.Fatal("blackhole must be the fallback only")
	}
	if !strings.Contains(string(data), `"tolerance":2.5`) || !strings.Contains(string(data), `"expected":-1`) {
		t.Fatal("normalization belongs to Xray")
	}
	if bin := os.Getenv("XRAY_ZAKOP_BIN"); bin != "" {
		cmd := exec.Command(bin, "run", "-test", "-config", "stdin:")
		cmd.Stdin = strings.NewReader(string(data))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	for _, bad := range []string{
		`{"protocol":"freedom","tag":"backup"}`,
		`{"protocol":"blackhole","tag":"backup","settings":{"response":{"type":"http"}}}`,
		`{"protocol":"blackhole","tag":"backup","unknown":true}`,
	} {
		group.Outbounds[1] = json.RawMessage(bad)
		o.XrayProfile = compact(group)
		if ValidateProfile(o) == nil {
			t.Fatal("accepted unsafe or lossy fallback")
		}
	}
}

func TestNativeGRPCSocketOptions(t *testing.T) {
	raw := `{"protocol":"vless","tag":"grpc","settings":{"address":"example.test","port":443,"id":"` + uuid + `"},"streamSettings":{"network":"grpc","grpcSettings":{"mode":false,"serviceName":"svc"},"sockopt":{"tcpFastOpen":true,"tcpNoDelay":true,"tcpKeepAliveIdle":45,"tcpKeepAliveInterval":12,"tcpUserTimeout":15000}}}`
	for _, mode := range []string{"true", "false"} {
		nodes, _, err := ParseSubscription(strings.Replace(raw, `"mode":false`, `"mode":`+mode, 1))
		if err != nil || len(nodes) != 1 || nodes[0].Outbound.Type != "xray" {
			t.Fatal("native settings must be editable", err)
		}
		data, err := HTTPClients([]config.Outbound{nodes[0].Outbound}, []int{12345})
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{`"multiMode":` + mode, `"tcpKeepAliveIdle":45`, `"tcpKeepAliveInterval":12`, `"tcpUserTimeout":15000`, `"tcpFastOpen":true`} {
			if !strings.Contains(string(data), field) {
				t.Fatal("lost", field)
			}
		}
	}
	for _, item := range []string{`"dialerProxy":"direct"`, `"mark":3`, `"interface":"lo"`, `"tcpNoDelay":false`, `"unknown":true`} {
		_, _, err := buildNative(json.RawMessage(strings.Replace(raw, `"tcpNoDelay":true`, item, 1)), "check")
		if err == nil || !strings.Contains(err.Error(), "sockopt") {
			t.Fatalf("expected sockopt diagnostic, got %v", err)
		}
	}
	_, _, err := buildNative(json.RawMessage(strings.Replace(raw, `"mode":false`, `"mode":false,"multiMode":true`, 1)), "check")
	if err == nil {
		t.Fatal("accepted conflicting modes")
	}
}

func TestLegacyXHTTPPosts(t *testing.T) {
	extra := `{"scMaxConcurrentPosts":4,"xmux":{"maxConcurrency":3},"scMaxBufferedPosts":8}`
	nodes, warning, err := ParseSubscription(vless + "type=xhttp&extra=" + url.QueryEscape(extra))
	if err != nil || len(nodes) != 1 || !strings.Contains(warning, "scMaxConcurrentPosts") || !strings.Contains(nodes[0].Ignored, "scMaxConcurrentPosts") || !strings.Contains(nodes[0].Outbound.Xray.Extra, "scMaxConcurrentPosts") {
		t.Fatal("legacy value must stay editable and reported", err)
	}
	data, err := HTTPClients([]config.Outbound{nodes[0].Outbound}, []int{12345})
	if err != nil || strings.Contains(string(data), "scMaxConcurrentPosts") || !strings.Contains(string(data), `"maxConcurrency":3`) || !strings.Contains(string(data), `"scMaxBufferedPosts":8`) {
		t.Fatal("legacy option changed XMUX or buffering", err)
	}
	if _, err := ParseNode(vless + "type=xhttp&extra=" + url.QueryEscape(`{"scMaxConcurrentPosts":{"unexpected":1}}`)); err == nil {
		t.Fatal("invalid option ignored")
	}
}
