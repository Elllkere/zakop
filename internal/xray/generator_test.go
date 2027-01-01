package xray

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
)

const uuid = "a3482e88-686a-4a58-8126-99c9df64b060"
const vless = "vless://" + uuid + "@127.0.0.1:443?"
const hy2 = "hy2://auth@127.0.0.1:443?sni=example.test"
const salamander = "&obfs=salamander&obfs-password=mask%2Bsecret"
const udpMask = `{"udp":[{"type":"salamander","settings":{"password":"mask+secret"}}]}`
const edgeReality = vless + "encryption=none&flow=xtls-rprx-vision&fp=edge&pbk=6pFSZEAxUEdlSP2rlegDQl3ZM93KZ6VL-pSbGnHg1mU&security=reality&sid=0123&sni=example.test&spx=&support-x25519mlkem768=true&type=tcp#se-vless"
const edgeHysteria = hy2 + "&alpn=h3&fp=edge" + salamander + "&security=tls#se-hyst"
const quicMask = `{"quicParams":{"congestion":"bbr","bbrProfile":"standard","keepAlivePeriod":10,"disableGSO":true}}`
const customHeader = `{"tcp":[{"type":"header-custom","settings":{"clients":[[{"type":"hex","delay":0,"packet":"16030100050000000001"}]],"servers":[[{"type":"hex","delay":0,"packet":"16030300050200000100"}]]}}]}`

func TestTCPHeaderCustom(t *testing.T) {
	out := preview(t, vless+"fm="+url.QueryEscape(customHeader))
	for _, want := range []string{"header-custom", "16030100050000000001", "16030300050200000100"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %s", want)
		}
	}
	for _, bad := range []string{
		strings.Replace(customHeader, "160301", "xyz", 1),
		strings.Replace(customHeader, "delay", "unknown", 1),
		strings.Replace(customHeader, "header-custom", "fragment", 1),
	} {
		if _, err := ParseNode(vless + "fm=" + url.QueryEscape(bad)); err == nil {
			t.Fatal("invalid header accepted")
		}
	}
}

const fragment = `{"tcp":[{"type":"fragment","settings":{"packets":"tlshello","length":"30-60","delay":"1-3","maxSplit":"3-5"}}]}`

func preview(t *testing.T, link string) []byte {
	t.Helper()
	p, err := importer.ParseProfile(link)
	if err != nil {
		t.Fatal(err)
	}
	data, err := Preview(p, 10808)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestXHTTP(t *testing.T) {
	extra := `{"xmux":{"maxConcurrency":"4-8"},"headers":{"X-Test":"a+b"},"xPaddingBytes":"100-200"}`
	data := preview(t, vless+"type=splithttp&security=tls&sni=site.test&mode=packet-up&path=%2Fa%2Bb&host=front.test&extra="+url.QueryEscape(extra)+"&fm="+url.QueryEscape(fragment))
	var doc struct {
		Inbounds []struct {
			Listen string
			Port   int
		}
		Outbounds []struct {
			StreamSettings struct {
				Network       string
				XHTTPSettings struct {
					Host, Path, Mode string
					Extra            struct{ Headers map[string]string }
				}
				FinalMask struct {
					TCP []struct{ Settings map[string]string }
				}
			}
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	in, s := doc.Inbounds[0], doc.Outbounds[0].StreamSettings
	x := s.XHTTPSettings
	if in.Listen != "127.0.0.1" || in.Port != 10808 || s.Network != "xhttp" || x.Host != "front.test" || x.Mode != "packet-up" || x.Path != "/a+b" || x.Extra.Headers["X-Test"] != "a+b" || s.FinalMask.TCP[0].Settings["delay"] != "1-3" {
		t.Fatalf("unexpected config: %s", data)
	}
}

func TestEdgeSubscription(t *testing.T) {
	nodes, warning, err := importer.ParseWith(edgeReality+"\n"+edgeHysteria, ParseNode)
	if err != nil || len(nodes) != 2 || nodes[0].Ignored != "" || nodes[1].Ignored != "" || warning != "" {
		t.Fatalf("unexpected diagnostics: %v %s", err, warning)
	}
	v := nodes[0].Outbound
	if !v.Reality || v.UTLSFingerprint != "edge" || v.Flow != "xtls-rprx-vision" {
		t.Fatal("lost REALITY options")
	}
	h, err := Outbound(importer.StoredProfile(nodes[1].Outbound), "hy")
	if err != nil {
		t.Fatal(err)
	}
	stream := h["streamSettings"].(object)
	tls := stream["tlsSettings"].(object)
	if stream["security"] != "tls" || strings.Join(tls["alpn"].([]string), ",") != "h3" || tls["fingerprint"] != "edge" {
		t.Fatal("incorrect QUIC TLS profile")
	}
	if _, err := ParseNode(hy2 + "&security=none"); err == nil {
		t.Fatal("accepted conflicting security")
	}
	for _, invalid := range []string{"not-json", `{"quicParams":[]}`, `{"quicParams":"invalid"}`, `{"udp":[{"type":"other"}]}`, `{"udp":[{"type":"salamander","settings":{"password":"different"}}]}`} {
		if _, err := ParseNode(hy2 + salamander + "&fm=" + url.QueryEscape(invalid)); err == nil || strings.Contains(err.Error(), "TCP") {
			t.Fatalf("incorrect non-TCP fm diagnosis: %v", err)
		}
	}
}

func TestHysteriaQUICSubscription(t *testing.T) {
	combined := strings.TrimSuffix(quicMask, "}") + "," + strings.TrimPrefix(udpMask, "{")
	links := hy2 + "&fp=edge&fm=" + url.QueryEscape(quicMask) + "#11\n" +
		strings.Replace(hy2, ":443", ":8443", 1) + "&fp=edge&fm=" + url.QueryEscape(combined) + "#12"
	nodes, warning, err := importer.ParseWith(links, ParseNode)
	if err != nil || len(nodes) != 2 || warning != "" {
		t.Fatalf("unexpected subscription diagnostics: %v %s", err, warning)
	}
	path := filepath.Join(t.TempDir(), "zakop")
	if err := os.WriteFile(path, []byte("config main 'main'\nconfig subscription 'sub'\n option url 'https://example.test/sub'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var tags [2]string
	for pass := 0; pass < 2; pass++ {
		count, err := importer.ApplyNodes(nodes, importer.ApplyOptions{ConfigPath: path, Source: "sub", Subscription: true, Replace: true})
		if err != nil || count != 2 {
			t.Fatalf("applied %d nodes: %v", count, err)
		}
		cfg, err := config.LoadFile(path)
		if err != nil || len(cfg.Outbounds) != 2 {
			t.Fatalf("could not reload both outbounds: %v", err)
		}
		for i, o := range cfg.Outbounds {
			if pass > 0 && o.Tag != tags[i] {
				t.Fatal("subscription refresh changed tag")
			}
			tags[i] = o.Tag
			if o.UTLSFingerprint != "edge" || strings.Contains(o.Xray.FinalMask, "secret") {
				t.Fatal("fingerprint missing or password stored in FinalMask text field")
			}
			out, err := Outbound(importer.StoredProfile(o), o.Tag)
			if err != nil {
				t.Fatal(err)
			}
			mask := out["streamSettings"].(object)["finalmask"].(object)
			q := mask["quicParams"].(object)
			if q["congestion"] != "bbr" || q["bbrProfile"] != "standard" || q["keepAlivePeriod"] != json.Number("10") || q["disableGSO"] != true {
				t.Fatal("lost native QUIC settings")
			}
			if (mask["udp"] != nil) != (i == 1) || (i == 1 && o.HysteriaObfsPassword != "mask+secret") {
				t.Fatal("incorrect Salamander settings")
			}
		}
	}
}

func TestHysteriaQUICRates(t *testing.T) {
	const fm = `{"quicParams":{"congestion":"force-brutal","brutalUp":"5mbps"}}`
	node, err := ParseNode(hy2 + salamander + "&upmbps=8&downmbps=32&fm=" + url.QueryEscape(fm))
	if err != nil {
		t.Fatal(err)
	}
	out, err := Outbound(importer.StoredProfile(node.Outbound), "hy")
	if err != nil {
		t.Fatal(err)
	}
	mask := out["streamSettings"].(object)["finalmask"].(object)
	q := mask["quicParams"].(object)
	if mask["udp"] == nil || q["congestion"] != "force-brutal" || q["brutalUp"] != "5mbps" || q["brutalDown"] != "32000000bps" {
		t.Fatal("native QUIC settings must take precedence over legacy rates")
	}
}

func TestHysteriaOptions(t *testing.T) {
	for _, tt := range []struct {
		query, up, down string
		obfs            bool
	}{
		{"", "", "", false},
		{"&upmbps=0&downmbps=0", "", "", false},
		{salamander, "", "", true},
		{"&fm=" + url.QueryEscape(udpMask), "", "", true},
		{salamander + "&fm=" + url.QueryEscape(udpMask), "", "", true},
		{"&up_mbps=1", "1000000bps", "", false},
		{"&down_mbps=100", "", "100000000bps", false},
		{salamander + "&upmbps=8&downmbps=32", "8000000bps", "32000000bps", true},
	} {
		t.Run(tt.query, func(t *testing.T) {
			node, err := ParseNode(hy2 + tt.query)
			if err != nil {
				t.Fatal(err)
			}
			out, err := Outbound(importer.StoredProfile(node.Outbound), "edge")
			if err != nil {
				t.Fatal(err)
			}
			stream := out["streamSettings"].(object)
			if stream["hysteriaSettings"].(object)["auth"] != "auth" || stream["security"] != "tls" {
				t.Fatal("lost Hysteria2 authentication or TLS")
			}
			mask, present := stream["finalmask"].(object)
			rate := tt.up != "" || tt.down != ""
			if present != (tt.obfs || rate) || (mask["udp"] != nil) != tt.obfs || (mask["quicParams"] != nil) != rate {
				t.Fatal("unexpected mask or congestion settings")
			}
			if tt.obfs {
				udp := mask["udp"].([]object)
				if len(udp) != 1 || udp[0]["type"] != "salamander" || udp[0]["settings"].(object)["password"] != "mask+secret" {
					t.Fatal("lost Salamander settings")
				}
			}
			if rate {
				q := mask["quicParams"].(object)
				up, _ := q["brutalUp"].(string)
				down, _ := q["brutalDown"].(string)
				if q["congestion"] != "brutal" || up != tt.up || down != tt.down {
					t.Fatalf("unexpected bandwidth: %v", q)
				}
			}
		})
	}
	for _, bad := range []string{"&obfs=unknown", "&obfs=salamander", "&obfs-password=hidden", "&upmbps=-1", "&fm=" + url.QueryEscape(fragment)} {
		if _, err := ParseNode(hy2 + bad); err == nil || strings.Contains(err.Error(), "hidden") {
			t.Errorf("missing or unsafe Hysteria2 error: %v", err)
		}
	}
}

func TestRejectLossyConversion(t *testing.T) {
	for _, query := range []string{
		"type=http", "type=quic", "type=xhttp&extra=null", "type=xhttp&extra=%5B%5D",
		"type=xhttp&extra=" + url.QueryEscape(`{"downloadSettings":{"address":"other.test"}}`),
		"fm=" + url.QueryEscape(strings.Replace(fragment, "delay", "interval", 1)),
		"fm=" + url.QueryEscape(`{"udp":[]}`), "fm=invalid", "security=tls&allowInsecure=1",
	} {
		p, err := importer.ParseProfile(vless + query)
		if err == nil {
			_, err = Preview(p, 10808)
		}
		if err == nil {
			t.Errorf("accepted %s", query)
		}
	}
}

func TestCoreAcceptsPreview(t *testing.T) {
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		t.Skip("set XRAY_BIN to validate with Xray-core")
	}
	links := map[string]string{
		"header-custom": vless + "fm=" + url.QueryEscape(customHeader),
		"edge-reality":  edgeReality,
		"edge-hy2":      edgeHysteria,
		"hy2-quic":      hy2 + "&fp=edge&fm=" + url.QueryEscape(quicMask),
		"hy2-quic-obfs": hy2 + salamander + "&fp=edge&fm=" + url.QueryEscape(quicMask),
		"hy2-fm":        hy2 + "&fm=" + url.QueryEscape(udpMask),
		"reality":       vless + "type=tcp&security=reality&sni=example.test&fp=chrome&pbk=6pFSZEAxUEdlSP2rlegDQl3ZM93KZ6VL-pSbGnHg1mU&sid=0123&flow=xtls-rprx-vision",
		"grpc":          vless + "type=grpc&serviceName=foo&mode=multi&authority=front.test&security=tls",
		"ws":            "trojan://pass@127.0.0.1:443?type=ws&path=%2Fws&sni=example.test",
		"httpupgrade":   vless + "type=httpupgrade&host=example.test&path=%2Ftest",
		"ss":            "ss://aes-128-gcm:pass@127.0.0.1:443",
		"hy2":           hy2,
		"hy2-obfs":      hy2 + salamander,
		"hy2-speed":     hy2 + "&upmbps=5",
		"hy2-both":      hy2 + salamander + "&upmbps=5&downmbps=20",
	}
	for _, mode := range []string{"auto", "packet-up", "stream-up", "stream-one"} {
		links[mode] = vless + "security=tls&sni=example.test&type=xhttp&path=%2Ftest&mode=" + mode + "&extra=" + url.QueryEscape(`{"xPaddingBytes":"20-50"}`) + "&fm=" + url.QueryEscape(fragment)
	}
	for name, link := range links {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "preview.json")
			if err := os.WriteFile(file, preview(t, link), 0600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(bin, "run", "-test", "-config", file).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}

func TestXrayShadowsocksMethods(t *testing.T) {
	for _, method := range []string{"aes-128-ctr", "aes-192-ctr", "aes-256-ctr", "aes-128-cfb", "aes-192-cfb", "aes-256-cfb", "chacha20", "chacha20-ietf", "rc4-md5", "unknown"} {
		link := "ss://" + method + ":private@127.0.0.1:443"
		if _, err := ParseNode(link); err == nil || !strings.Contains(err.Error(), "Shadowsocks method") || strings.Contains(err.Error(), "private") {
			t.Fatalf("unexpected %s result: %v", method, err)
		}
	}
	const key16 = "AAAAAAAAAAAAAAAAAAAAAA=="
	const key32 = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	for _, tc := range []struct{ method, key string }{
		{"aes-128-gcm", "pass"}, {"aes-256-gcm", "pass"}, {"chacha20-ietf-poly1305", "pass"}, {"xchacha20-ietf-poly1305", "pass"},
		{"aead_aes_128_gcm", "pass"}, {"chacha20-poly1305", "pass"},
		{"2022-blake3-aes-128-gcm", key16 + ":" + key16}, {"2022-blake3-aes-256-gcm", key32}, {"2022-blake3-chacha20-poly1305", key32},
	} {
		node, err := ParseNode("ss://" + tc.method + ":" + url.PathEscape(tc.key) + "@127.0.0.1:443")
		if err != nil || node.Outbound.Password != tc.key {
			t.Errorf("%s: %v", tc.method, err)
		}
	}
	if _, err := ParseNode("ss://2022-blake3-aes-128-gcm:bad@127.0.0.1:443"); err == nil {
		t.Fatal("accepted invalid key")
	}
}

func TestXrayMixedSubscription(t *testing.T) {
	bad := []string{
		"ss://rc4-md5:private@127.0.0.1:443",
		vless + "security=reality&sni=site.test&pbk=private",
		strings.Replace(edgeReality, "sid=0123", "sid=1", 1),
		strings.Replace(edgeReality, "sid=0123", "sid=zz", 1),
		strings.Replace(edgeReality, "spx=", "spx=bad", 1),
		strings.Replace(edgeReality, "spx=", "pqv=private", 1),
	}
	nodes, warning, err := importer.ParseWith(strings.Join(append(bad, edgeHysteria), "\n"), ParseNode)
	if err != nil || len(nodes) != 1 || nodes[0].Outbound.Type != "hysteria2" || !strings.Contains(warning, "Skipped 6") || strings.Contains(warning, "private") {
		t.Fatalf("bad subscription isolation: %v, %s", err, warning)
	}
}
