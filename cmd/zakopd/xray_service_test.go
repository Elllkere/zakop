package main

import (
	"fmt"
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
	"github.com/elllkere/zakop/internal/importer"
)

func useTestXray(t *testing.T) {
	t.Helper()
	bin := xrayBin
	t.Cleanup(func() { xrayBin = bin })
	xrayBin = os.Getenv("XRAY_ZAKOP_BIN")
}

func TestOutboundProblems(t *testing.T) {
	useTestXray(t)
	nodes, err := config.ParseOutbounds(routerUCI + `
config outbound 'invalid'
 option type 'tuic'
config outbound 'unverified'
 option type 'trojan'
 option server 'example.test'
 option port '443'
 option password 'secret'
 option insecure '1'
`)
	if err != nil {
		t.Fatal(err)
	}
	nodes[0].Transport = "ws"
	nodes[1].Transport = "grpc"
	problems := outboundProblems(nodes)
	if len(problems) != 2 || problems["invalid"] == "" || !strings.Contains(problems["unverified"], "allowInsecure") {
		t.Fatalf("deprecated transports must remain usable: %v", problems)
	}

}

func TestXrayServiceImport(t *testing.T) {
	useTestXray(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "uci")
	links := filepath.Join(dir, "links")
	if err := os.WriteFile(path, []byte("config main 'main'\n option enabled '1'\n option routing_mode 'global'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	extra := `{"headers":{"X-Test":"a+b"},"xPaddingBytes":"100-200"}`
	fm := `{"tcp":[{"type":"fragment","settings":{"packets":"tlshello","length":"30-60","delay":"1-3"}}]}`
	link := "vless://a3482e88-686a-4a58-8126-99c9df64b060@127.0.0.1:443?security=tls&sni=site.test&alpn=h2%2Chttp%2F1.1&type=xhttp&mode=packet-up&path=%2Fa%2Bb&extra=" + url.QueryEscape(extra) + "&fm=" + url.QueryEscape(fm)
	if err := os.WriteFile(links, []byte(link), 0600); err != nil {
		t.Fatal(err)
	}
	if err := commandImportURI(importOptions{configPath: path, filePath: links}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Outbounds) != 1 {
		t.Fatal("missing node")
	}
	o := cfg.Outbounds[0]
	if strings.Join(o.ALPN, ",") != "h2,http/1.1" || o.Xray.Path != "/a+b" || o.Xray.Extra != extra || o.Xray.FinalMask != fm || o.Xray.Mode != "packet-up" {
		t.Fatalf("lost Xray options: %+v", o.Xray)
	}
	opts := options{configPath: path, outDir: filepath.Join(dir, "runtime"), skipRuntimeChecks: true}
	if _, _, _, err := compile(opts); err != nil {
		t.Fatal(err)
	}
	if err := xrayRuntime(cfg, opts, true); err != nil {
		t.Fatal(err)
	}
	if xrayBin != "" {
		if err := commandCheck(opts); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Outbounds[0].Xray.Path = "/changed"
	if err := xrayRuntime(cfg, opts, true); err == nil {
		t.Fatal("accepted stale policy")
	}
}

func TestXrayTemporaryClients(t *testing.T) {
	useTestXray(t)
	if xrayBin == "" {
		t.Skip("set XRAY_ZAKOP_BIN")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer server.Close()
	port, err := freeLocalPort()
	if err != nil {
		t.Fatal(err)
	}
	const uuid = "a3482e88-686a-4a58-8126-99c9df64b060"
	path := filepath.Join(t.TempDir(), "server.json")
	data := fmt.Sprintf(`{"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"vless","settings":{"decryption":"none","clients":[{"id":"%s"}]}}],"outbounds":[{"protocol":"freedom","settings":{"redirect":"%s","finalRules":[{"action":"allow","ip":["127.0.0.1"]}]}}]}`, port, uuid, server.Listener.Addr())
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(xrayBin, "run", "-config", path)
	cmd.Stdout = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	if err := waitForPort(port, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	good := config.Outbound{Tag: "good", Enabled: true, Type: "vless", Server: "127.0.0.1", Port: port, UUID: uuid}
	bad := good
	bad.Tag = "bad"
	bad.UUID = "b3482e88-686a-4a58-8126-99c9df64b060"
	target := "http://fixture.invalid/test"
	t.Setenv("NO_PROXY", "*")
	err = withXrayClients([]config.Outbound{good, bad}, func(proxies []string) error {
		if len(proxies) != 2 || proxies[0] == proxies[1] {
			return fmt.Errorf("missing proxy")
		}
		if _, err := xrayDelay(proxies[0], target); err != nil {
			return err
		}
		if _, err := xrayDelay(proxies[1], target); err == nil {
			return fmt.Errorf("bad member reached target")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Outbounds = []config.Outbound{good}
	err = withTemporaryProxyDo(cfg, "good", func(proxy string) error {
		if !strings.HasPrefix(proxy, "http://127.0.0.1:") {
			return fmt.Errorf("unexpected proxy")
		}
		_, err := xrayDelay(proxy, target)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestXrayIsolatesLegacyProfiles(t *testing.T) {
	useTestXray(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "uci")
	data := routerUCI + `
config outbound 'incomplete'
 option type 'tuic'
config outbound 'legacy'
 option type 'shadowsocks'
 option method 'aes-128-ctr'
 option password 'secret-do-not-use'
 option server '127.0.0.1'
 option port '12345'
config rule 'bad'
 option action 'proxy'
 option outbound 'legacy'
 list ip_cidr '198.51.100.0/24'
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfigForManagement(path)
	if err != nil {
		t.Fatal(err)
	}
	problems := outboundProblems(cfg.EnabledCustomOutbounds())
	if len(problems) != 2 || problems["incomplete"] == "" || problems["legacy"] != "unsupported Shadowsocks method for Xray" {
		t.Fatalf("unexpected errors %v", problems)
	}
	links := filepath.Join(dir, "links")
	if err := os.WriteFile(links, []byte("ss://rc4-md5:private@127.0.0.1:443\nss://aes-128-gcm:usable@127.0.0.1:443\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := commandImportURI(importOptions{configPath: path, filePath: links}); err != nil {
		t.Fatal(err)
	}
	opts := options{configPath: path, outDir: filepath.Join(dir, "runtime"), skipRuntimeChecks: true}
	cfg, _, jsonPath, err := compile(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Outbounds) != 6 || len(outboundProblems(cfg.Outbounds)) != 3 {
		t.Fatalf("unexpected imported count %d", len(cfg.Outbounds))
	}
	generated, err := os.ReadFile(jsonPath)
	if err != nil || strings.Contains(string(generated), "secret-do-not-use") || strings.Contains(string(generated), "usable") {
		t.Fatalf("incompatible or unused profile included: %v", err)
	}
	if xrayBin != "" {
		if err := commandCheck(opts); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := config.Parse(strings.Replace(data, "option outbound 'legacy'", "option outbound 'missing'", 1)); err == nil {
		t.Fatal("missing rule target accepted")
	}
}

func TestSubscriptionPlaceholderHapp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uci")
	response, err := os.ReadFile("../../internal/xray/testdata/happ.json")
	if err != nil {
		t.Fatal(err)
	}
	var agents []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		agents = append(agents, r.UserAgent())
		if r.UserAgent() == happAgent && r.Header.Get("Accept") == "application/json" {
			w.Write(response)
			return
		}
		fmt.Fprint(w, "vless://secret@120:443#Auto\ntrojan://secret@other.test:443#Other\n")
	}))
	defer server.Close()
	data := `config main 'main'
 option enabled '1'
config subscription 'sub'
 option url '` + server.URL + `'
config outbound 'existing'
 option type 'vless'
 option label 'Auto'
 option uuid 'secret'
 option subscription 'sub'
 option server '120'
 option port '443'
config rule 'select'
 option action 'proxy'
 option outbound 'existing'
 list domain_equals 'example.test'
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := commandSubscriptionsUpdate(subscriptionOptions{configPath: path, name: "sub"}); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Outbounds) != 2 || cfg.Outbounds[0].Tag != "existing" || cfg.Outbounds[0].Type != "balancer" || cfg.Outbounds[1].Server != "other.test" || len(outboundProblems(cfg.Outbounds)) != 0 {
			t.Fatal("failed to replace placeholder, keep rules or preserve peers")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(agents, ",") != "zakop/1,Happ/2.0 zakopW/1,zakop/1,Happ/2.0 zakopW/1" {
		t.Fatalf("agents: %v", agents)
	}
}

func TestConfirmedPlaceholderDoesNotBecomeUnrelatedGroup(t *testing.T) {
	fixture, err := os.ReadFile("../../internal/xray/testdata/happ.json")
	if err != nil {
		t.Fatal(err)
	}
	happ := strings.TrimSuffix(strings.TrimSpace(string(fixture)), "]") + `,{"remarks":"Title","outbounds":[{"protocol":"vless","tag":"fake","settings":{"address":"123","port":443,"id":"example"}}]}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() == happAgent && r.Header.Get("Accept") == "application/json" {
			fmt.Fprint(w, happ)
			return
		}
		fmt.Fprintln(w, "vless://example@123:443#Title")
	}))
	defer server.Close()
	nodes, warning, err := subscriptionNodes(config.Defaults(), config.Subscription{Name: "test", URL: server.URL})
	if err != nil || len(nodes) != 2 || nodes[0].Outbound.Server != "123" || nodes[1].Outbound.Type != "balancer" || !strings.Contains(warning, "no matching balancer") || strings.Contains(warning, "refresh the subscription") {
		t.Fatal("numeric title misidentified", err, warning)
	}
}

func TestHappRefreshKeepsBalancerAndUpdatesPeers(t *testing.T) {
	fixture, err := os.ReadFile("../../internal/xray/testdata/happ.json")
	if err != nil {
		t.Fatal(err)
	}
	good := string(fixture)
	path := filepath.Join(t.TempDir(), "uci")
	var original string
	for i, tc := range []struct{ response, warning string }{
		{good, ""},
		{"not JSON", "non-JSON"},
		{"[", "invalid Xray"},
		{strings.Replace(good, `"eu"`, `"missing"`, 1), "selector matches no servers"},
		{`[{"remarks":"Auto","outbounds":[{"protocol":"vless","tag":"fake","settings":{"address":"120","port":443,"id":"example"}}]}]`, "numeric placeholder"},
		{strings.Replace(strings.Replace(strings.Replace(good, "[", "[{},", 1), `"Auto"`, `" Auto "`, 1), "a.test", "recovered.test", 1), "skipped 1"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.UserAgent() == "zakop/1" {
				fmt.Fprintf(w, "vless://secret@120:443#Auto\ntrojan://secret@peer%d.test:443#Other\n", i)
				return
			}
			fmt.Fprint(w, tc.response)
		}))
		defer server.Close()
		if i == 0 {
			if err := os.WriteFile(path, []byte("config main 'main'\nconfig subscription 'sub'\n option url 'https://example.test'\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cfg, err := config.LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		nodes, warning, err := subscriptionNodes(cfg, config.Subscription{Name: "sub", URL: server.URL})
		if err != nil || !strings.Contains(warning, tc.warning) || (tc.warning == "" && warning != "") {
			t.Fatalf("step %d: %v, %s", i, err, warning)
		}
		if _, err := importer.ApplyNodes(nodes, importer.ApplyOptions{ConfigPath: path, Source: "sub", Subscription: true, Replace: true}); err != nil {
			t.Fatal(err)
		}
		updated, err := config.LoadFile(path)
		if err != nil || len(updated.Outbounds) != 2 || updated.Outbounds[1].Server != fmt.Sprintf("peer%d.test", i) {
			t.Fatalf("step %d: peer not updated: %v", i, err)
		}
		group := updated.Outbounds[0]
		if i == 0 {
			original = group.XrayProfile
			continue
		}
		if group.Type != "balancer" || group.Tag != cfg.Outbounds[0].Tag {
			t.Fatal("lost balancer or tag")
		}
		if strings.Contains(tc.response, "recovered.test") {
			if !strings.Contains(group.XrayProfile, "recovered.test") {
				t.Fatal("did not recover")
			}
		} else if group.XrayProfile != original || !strings.Contains(warning, "kept balancer") {
			t.Fatalf("step %d: failed to keep original: %s", i, warning)
		}
	}
}
