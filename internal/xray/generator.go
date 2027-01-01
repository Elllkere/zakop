// Package xray builds Xray-core configurations.
// It does not install a service or change the active packet policy.
package xray

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
)

type object = map[string]any

// Preview exposes one explicitly selected outbound on loopback only.
func Preview(p importer.Profile, port int) ([]byte, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid SOCKS port")
	}
	in := object{"listen": "127.0.0.1", "port": port, "protocol": "socks", "settings": object{"udp": true, "ip": "127.0.0.1"}}
	if p.Outbound.Type == "balancer" {
		in["tag"] = "preview"
		doc := Router{
			Inbounds: []object{in}, Log: object{"loglevel": "warning"},
			Routing:   object{"rules": []object{{"inboundTag": []string{"preview"}, "balancerTag": "preview"}}},
			Outbounds: []object{{"tag": "blocked", "protocol": "blackhole"}},
		}
		if err := doc.addGroup(p.Outbound, "preview"); err != nil {
			return nil, err
		}

		return json.MarshalIndent(doc, "", "  ")
	}
	out, err := Outbound(p, "preview")
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(object{
		"log":       object{"loglevel": "warning"},
		"inbounds":  []object{in},
		"outbounds": []object{out},
	}, "", "  ")
}

func Outbound(p importer.Profile, tag string) (object, error) {
	return buildOutbound(&p, tag)
}

// Normalize the imported profile alongside the configuration we validate.
func buildOutbound(p *importer.Profile, tag string) (object, error) {
	if p.Outbound.Type == "xray" {
		_, out, err := buildNative(json.RawMessage(p.Outbound.XrayProfile), tag)
		return out, err
	}
	if p.Outbound.ImportError != "" {
		return nil, fmt.Errorf("%s", p.Outbound.ImportError)
	}
	if importer.NumericServer(p.Outbound.Server) {
		if p.Outbound.Subscription != "" {
			return nil, fmt.Errorf("Numeric placeholder — subscription supplied no matching balancer or server")
		}
		return nil, fmt.Errorf("Numeric address placeholder — refresh the subscription for the balancer JSON")
	}
	quic, err := normalizeHysteriaMask(p)
	if err != nil {
		return nil, err
	}
	o := p.Outbound
	if err := o.ValidateFields(); err != nil {
		return nil, err
	}
	if (p.Encryption != "" && o.Type != "vless") ||
		((p.SpiderX != "" || p.MLDSA != "") && !o.Reality) ||
		((p.Pin != "" || p.VerifyName != "" || p.ECH != "") && (!o.TLS || o.Reality)) {
		return nil, fmt.Errorf("Xray options do not match protocol or TLS settings")
	}
	if (p.Authority != "" && o.Transport != "grpc") ||
		((p.Extra != "" || p.Host != "" || p.Path != "") && o.Transport != "xhttp") {
		return nil, fmt.Errorf("Xray options do not match transport")
	}
	if o.Transport != "xhttp" && p.Mode != "" && !(o.Transport == "grpc" && (p.Mode == "gun" || p.Mode == "multi")) {
		return nil, fmt.Errorf("invalid Xray transport mode")
	}
	settings := object{"address": o.Server, "port": o.Port}
	protocol := o.Type
	switch o.Type {
	case "vless":
		if p.Encryption == "" {
			p.Encryption = "none"
		}
		settings["id"], settings["encryption"], settings["flow"] = o.UUID, p.Encryption, o.Flow
	case "hysteria2":
		protocol, settings["version"] = "hysteria", 2
		p.Outbound.TLS = true
	case "trojan":
		settings["password"] = o.Password
	case "shadowsocks":
		if err := validateShadowsocks(o.Method, o.Password); err != nil {
			return nil, err
		}
		settings["method"], settings["password"] = o.Method, o.Password
	default:
		return nil, fmt.Errorf("unsupported Xray protocol")
	}
	if o.PacketEncoding != "" && o.PacketEncoding != "xudp" {
		return nil, fmt.Errorf("unsupported packet encoding for Xray")
	}
	switch {
	case o.Insecure:
		return nil, fmt.Errorf("this Xray version removed allowInsecure, a verifiable TLS certificate is required")
	case o.ECH:
		return nil, fmt.Errorf("cannot convert sing-box ECH settings to Xray")
	case o.WSEarlyData != 0 || o.WSEarlyDataHeader != "":
		return nil, fmt.Errorf("cannot convert WebSocket early data to Xray")
	}
	stream, err := streamSettings(p, true)
	if err != nil {
		return nil, err
	}
	if o.Type == "hysteria2" {
		mask, err := hysteriaMask(o, quic)
		if err != nil {
			return nil, err
		}
		if len(mask) > 0 {
			stream["finalmask"] = mask
		}
		stream["network"] = "hysteria"
		stream["hysteriaSettings"] = object{"version": 2, "auth": o.Password}
	}
	return object{"tag": tag, "protocol": protocol, "settings": settings, "streamSettings": stream}, nil
}

// Match the methods and key formats of the pinned Xray build. Never include
// userinfo from an invalid share link in an import or compatibility error.
func validateShadowsocks(method, password string) error {
	keyBytes := 32
	switch strings.ToLower(method) {
	case "aes-128-gcm", "aead_aes_128_gcm", "aes-256-gcm", "aead_aes_256_gcm",
		"chacha20-poly1305", "aead_chacha20_poly1305", "chacha20-ietf-poly1305",
		"xchacha20-poly1305", "aead_xchacha20_poly1305", "xchacha20-ietf-poly1305":
		return nil
	case "2022-blake3-aes-128-gcm":
		keyBytes = 16
	case "2022-blake3-aes-256-gcm":
	case "2022-blake3-chacha20-poly1305":
		if strings.Contains(password, ":") {
			return fmt.Errorf("invalid Shadowsocks 2022 key")
		}
	default:
		return fmt.Errorf("unsupported Shadowsocks method for Xray")
	}
	for _, key := range strings.Split(password, ":") {
		raw, err := base64.StdEncoding.DecodeString(key)
		if err != nil {
			raw = []byte(key)
		}
		if len(raw) != keyBytes {
			return fmt.Errorf("invalid Shadowsocks 2022 key")
		}
	}
	return nil
}

// Keep Salamander secrets in the existing password field, never in the
// generic FinalMask text input. Reject conflicting or unmodeled settings.
func normalizeHysteriaMask(p *importer.Profile) (object, error) {
	if p.Outbound.Type != "hysteria2" || p.FinalMask == "" {
		return nil, nil
	}
	o, raw := &p.Outbound, p.FinalMask
	var fm struct {
		QUIC object            `json:"quicParams"`
		TCP  []json.RawMessage `json:"tcp"`
		UDP  []struct {
			Type     string `json:"type"`
			Settings struct {
				Password string `json:"password"`
			} `json:"settings"`
		} `json:"udp"`
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	d.UseNumber()
	if !json.Valid([]byte(raw)) || d.Decode(&fm) != nil {
		return nil, fmt.Errorf("invalid or unsupported Hysteria2 fm (expected quicParams or UDP Salamander)")
	}
	if len(fm.TCP) != 0 {
		return nil, fmt.Errorf("Hysteria2 uses QUIC and cannot apply a TCP mask")
	}
	if err := checkKeys("quicParams", fm.QUIC, "congestion bbrProfile brutalUp brutalDown brutalDisableLossCompensation initStreamReceiveWindow maxStreamReceiveWindow initConnectionReceiveWindow maxConnectionReceiveWindow maxIdleTimeout keepAlivePeriod disablePathMTUDiscovery disableChromeParrot disableGSO maxIncomingStreams disableStatelessReset"); err != nil {
		return nil, err
	}
	if q := fm.QUIC; q != nil {
		var params struct {
			Congestion, BbrProfile, BrutalUp, BrutalDown                                                                   string
			BrutalDisableLossCompensation, DisablePathMTUDiscovery, DisableChromeParrot, DisableGSO, DisableStatelessReset bool
			InitStreamReceiveWindow, MaxStreamReceiveWindow, InitConnectionReceiveWindow, MaxConnectionReceiveWindow       uint64
			MaxIdleTimeout, KeepAlivePeriod, MaxIncomingStreams                                                            int64
		}
		if err := decodeJSON(compact(q), &params); err != nil {
			return nil, fmt.Errorf("quicParams: %w", err)
		}
		switch strings.ToLower(params.Congestion) {
		case "", "brutal", "bbr", "reno":
		case "force-brutal":
			if params.BrutalUp == "" && o.HysteriaUpMbps == 0 {
				return nil, fmt.Errorf("quicParams.force-brutal requires brutalUp")
			}
		default:
			return nil, fmt.Errorf("unsupported quicParams.congestion")
		}
		switch strings.ToLower(params.BbrProfile) {
		case "", "conservative", "standard", "aggressive":
		default:
			return nil, fmt.Errorf("unsupported quicParams.bbrProfile")
		}
		if n := params.MaxIdleTimeout; n != 0 && (n < 4 || n > 120) {
			return nil, fmt.Errorf("quicParams.maxIdleTimeout must be 4–120")
		}
		if n := params.KeepAlivePeriod; n != 0 && (n < 2 || n > 60) {
			return nil, fmt.Errorf("quicParams.keepAlivePeriod must be 2–60")
		}
		if n := params.MaxIncomingStreams; n != 0 && n < 8 {
			return nil, fmt.Errorf("quicParams.maxIncomingStreams must be at least 8")
		}
		for _, n := range []uint64{params.InitStreamReceiveWindow, params.MaxStreamReceiveWindow, params.InitConnectionReceiveWindow, params.MaxConnectionReceiveWindow} {
			if n != 0 && n < 16384 {
				return nil, fmt.Errorf("quicParams receive windows must be at least 16384")
			}
		}
	}
	if fm.QUIC == nil && len(fm.UDP) == 0 {
		return nil, fmt.Errorf("Hysteria2 fm requires quicParams or UDP Salamander")
	}
	if len(fm.UDP) > 0 {
		if len(fm.UDP) != 1 || fm.UDP[0].Type != "salamander" || fm.UDP[0].Settings.Password == "" {
			return nil, fmt.Errorf("Hysteria2 fm requires one UDP Salamander mask with a password")
		}
		password := fm.UDP[0].Settings.Password
		if (o.HysteriaObfsType != "" && !strings.EqualFold(o.HysteriaObfsType, "salamander")) ||
			(o.HysteriaObfsPassword != "" && o.HysteriaObfsPassword != password) {
			return nil, fmt.Errorf("conflicting Hysteria2 obfs and fm settings")
		}
		o.HysteriaObfsType, o.HysteriaObfsPassword = "salamander", password
	}
	p.FinalMask = ""
	if fm.QUIC != nil {
		data, err := json.Marshal(object{"quicParams": fm.QUIC})
		if err != nil {
			return nil, err
		}
		p.FinalMask = string(data)
	}
	return fm.QUIC, nil
}

func hysteriaMask(o config.Outbound, q object) (object, error) {
	mask := object{}
	switch strings.ToLower(o.HysteriaObfsType) {
	case "":
		if o.HysteriaObfsPassword != "" {
			return nil, fmt.Errorf("Hysteria2 obfuscation password requires an obfuscation type")
		}
	case "salamander":
		if o.HysteriaObfsPassword == "" {
			return nil, fmt.Errorf("Hysteria2 Salamander requires an obfuscation password")
		}
		mask["udp"] = []object{{"type": "salamander", "settings": object{"password": o.HysteriaObfsPassword}}}
	default:
		return nil, fmt.Errorf("unsupported Hysteria2 obfuscation type, expected salamander")
	}
	if o.HysteriaUpMbps != 0 || o.HysteriaDownMbps != 0 {
		// Xray's Mbps means 1024² bits/s. Preserve sing-quic's decimal Mbps
		// and leave an unspecified direction to protocol negotiation.
		// Explicit native settings take precedence over legacy rate fields.
		if q == nil {
			q = object{}
		}
		if _, ok := q["congestion"]; !ok {
			q["congestion"] = "brutal"
		}
		for key, mbps := range map[string]int{"brutalUp": o.HysteriaUpMbps, "brutalDown": o.HysteriaDownMbps} {
			if mbps < 0 || int64(mbps) > math.MaxInt64/1_000_000 {
				return nil, fmt.Errorf("Hysteria2 bandwidth out of range")
			}
			if _, present := q[key]; !present && mbps > 0 {
				q[key] = fmt.Sprintf("%dbps", int64(mbps)*1_000_000)
			}
		}
	}
	if q != nil {
		mask["quicParams"] = q
	}
	return mask, nil
}

func streamSettings(p *importer.Profile, allowDownload bool) (object, error) {
	o := p.Outbound
	stream := object{"network": o.Transport}
	switch o.Transport {
	case "", "raw", "tcp":
		stream["network"] = "raw"
	case "ws":
		stream["wsSettings"] = object{"host": o.WSHost, "path": o.WSPath}
	case "httpupgrade":
		stream["httpupgradeSettings"] = object{"host": o.HTTPUpgradeHost, "path": o.HTTPPath}
	case "grpc":
		stream["grpcSettings"] = object{"serviceName": o.GRPCServiceName, "multiMode": p.Mode == "multi", "authority": p.Authority}
	case "xhttp":
		switch p.Mode {
		case "", "auto", "packet-up", "stream-up", "stream-one":
		default:
			return nil, fmt.Errorf("invalid XHTTP mode")
		}
		x := object{"mode": p.Mode, "host": p.Host, "path": p.Path}
		if p.Extra != "" {
			var extra object
			if decodeJSON(p.Extra, &extra) != nil || extra == nil {
				return nil, fmt.Errorf("XHTTP extra must be a JSON object")
			}
			download, hasDownload := extra["downloadSettings"]
			delete(extra, "downloadSettings")
			// The pinned core no longer reads this legacy SplitHTTP option.
			// XMUX and the server-side buffer limit have different meanings.
			if v, ok := extra["scMaxConcurrentPosts"]; ok {
				if _, _, ok := rangeBounds(v); !ok {
					return nil, fmt.Errorf("invalid XHTTP extra.scMaxConcurrentPosts")
				}
				delete(extra, "scMaxConcurrentPosts")
				p.Ignored = joinIgnored(p.Ignored, "XHTTP extra.scMaxConcurrentPosts")
			}
			if err := validateExtra(extra); err != nil {
				return nil, err
			}
			if hasDownload && download != nil {
				if !allowDownload {
					return nil, fmt.Errorf("recursive XHTTP downloadSettings unsupported")
				}
				if p.Mode == "stream-one" {
					return nil, fmt.Errorf("XHTTP stream-one cannot use downloadSettings")
				}
				nested, err := downloadStream(download, p)
				if err != nil {
					return nil, fmt.Errorf("XHTTP downloadSettings: %w", err)
				}
				extra["downloadSettings"] = nested
			}
			x["extra"] = extra
		}
		stream["xhttpSettings"] = x
	default:
		return nil, fmt.Errorf("unsupported transport for Xray")
	}
	if p.FinalMask != "" && o.Type != "hysteria2" {
		mask, err := finalMask(p.FinalMask)
		if err != nil {
			return nil, err
		}
		stream["finalmask"] = mask
	}
	if o.Reality {
		if o.RealityPublicKey == "" || o.ServerName == "" {
			return nil, fmt.Errorf("REALITY requires a public key and SNI")
		}
		if key, err := base64.RawURLEncoding.DecodeString(o.RealityPublicKey); err != nil || len(key) != 32 {
			return nil, fmt.Errorf("invalid REALITY public key")
		}
		if _, err := hex.DecodeString(o.RealityShortID); err != nil || len(o.RealityShortID) > 16 {
			return nil, fmt.Errorf("invalid REALITY short ID")
		}
		if p.MLDSA != "" {
			if key, err := base64.RawURLEncoding.DecodeString(p.MLDSA); err != nil || len(key) != 1952 {
				return nil, fmt.Errorf("invalid REALITY pqv")
			}
		}
		if p.SpiderX != "" && !strings.HasPrefix(p.SpiderX, "/") {
			return nil, fmt.Errorf("invalid REALITY spiderX")
		}
		if o.UTLSFingerprint == "" {
			o.UTLSFingerprint = "chrome"
		}
		stream["security"] = "reality"
		stream["realitySettings"] = object{
			"serverName": o.ServerName, "fingerprint": o.UTLSFingerprint,
			"password": o.RealityPublicKey, "shortId": o.RealityShortID,
			"spiderX": p.SpiderX, "mldsa65Verify": p.MLDSA,
		}
	} else if o.TLS {
		tls := object{"serverName": o.ServerName, "fingerprint": o.UTLSFingerprint,
			"minVersion": o.TLSMinVersion, "maxVersion": o.TLSMaxVersion,
			"cipherSuites":  strings.Join(o.TLSCipherSuites, ":"),
			"echConfigList": p.ECH, "pinnedPeerCertSha256": p.Pin, "verifyPeerCertByName": p.VerifyName}
		if len(o.ALPN) != 0 {
			tls["alpn"] = o.ALPN
		}
		stream["security"], stream["tlsSettings"] = "tls", tls
	}
	return stream, nil
}

// Validate static TCP header sequences without rewriting their encodings.
func validateTCPHeader(settings object) error {
	if err := checkKeys("header-custom", settings, "clients servers errors"); err != nil {
		return err
	}
	if len(settings) == 0 {
		return fmt.Errorf("header-custom requires TCP sequences")
	}
	for side, raw := range settings {
		sequences, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("header-custom %s requires an array", side)
		}
		for _, seq := range sequences {
			items, ok := seq.([]any)
			if !ok {
				return fmt.Errorf("invalid header-custom %s sequence", side)
			}
			for _, value := range items {
				item, ok := value.(object)
				if !ok {
					return fmt.Errorf("invalid header-custom TCP item")
				}
				if err := checkKeys("header-custom", item, "type delay packet"); err != nil {
					return err
				}
				if delay, set := item["delay"]; set {
					if lo, _, ok := rangeBounds(delay); !ok || lo < 0 {
						return fmt.Errorf("invalid header-custom delay")
					}
				}
				packet, ok := item["packet"].(string)
				switch item["type"] {
				case "hex":
					_, err := hex.DecodeString(packet)
					ok = ok && err == nil
				case "base64":
					_, err := base64.StdEncoding.DecodeString(packet)
					ok = ok && err == nil
				case "str":
				case "array", nil:
					var bytes []byte
					ok = item["packet"] != nil && json.Unmarshal([]byte(compact(item["packet"])), &bytes) == nil
				default:
					return fmt.Errorf("unsupported header-custom packet type")
				}
				if !ok {
					return fmt.Errorf("invalid header-custom packet")
				}
			}
		}
	}
	return nil
}

// Accept only native FinalMask fields. In particular, "interval"
// belongs to freedom.fragment and must not silently become zero delay.
func finalMask(raw string) (object, error) {
	var fm struct {
		TCP []struct {
			Type     string `json:"type"`
			Settings object `json:"settings"`
		} `json:"tcp"`
	}
	if decodeJSON(raw, &fm) != nil || len(fm.TCP) == 0 {
		return nil, fmt.Errorf("invalid or unsupported fm (expected TCP masks)")
	}
	for _, mask := range fm.TCP {
		switch mask.Type {
		case "header-custom":
			if err := validateTCPHeader(mask.Settings); err != nil {
				return nil, err
			}
			continue
		case "fragment":
			if mask.Settings["length"] == nil && mask.Settings["lengths"] == nil {
				return nil, fmt.Errorf("TCP fragment requires length or lengths")
			}
		default:
			return nil, fmt.Errorf("unsupported FinalMask TCP type")
		}
		if err := checkKeys("FinalMask fragment", mask.Settings, "packets length lengths delay delays maxSplit"); err != nil {
			return nil, err
		}
		for key, value := range mask.Settings {
			values := []any{value}
			switch key {
			case "packets":
				s, ok := value.(string)
				if ok && (s == "" || strings.EqualFold(s, "tlshello")) {
					continue
				}
				if !ok {
					return nil, fmt.Errorf("FinalMask packets requires a string")
				}
			case "lengths", "delays":
				values, _ = value.([]any)
				if len(values) == 0 {
					return nil, fmt.Errorf("FinalMask %s requires a nonempty array", key)
				}
			}
			for i, v := range values {
				lo, _, ok := rangeBounds(v)
				if !ok || lo < 0 || (lo == 0 && (key == "packets" || key == "length" || (key == "lengths" && i == len(values)-1))) {
					return nil, fmt.Errorf("invalid FinalMask %s range", key)
				}
			}
		}
	}
	return object{"tcp": fm.TCP}, nil
}

// ParseNode preserves only the modeled extensions, never the source URI in UCI.
func ParseNode(raw string) (importer.Node, error) {
	p, err := importer.ParseProfile(raw)
	if err != nil {
		return importer.Node{}, err
	}
	if _, err := buildOutbound(&p, "check"); err != nil {
		return importer.Node{}, err
	}
	return profileNode(p, raw), nil
}
func profileNode(p importer.Profile, raw string) importer.Node {
	if p.Encryption == "none" {
		p.Encryption = ""
	}
	if p.Mode == "gun" {
		p.Mode = ""
	}
	p.Outbound.Xray = p.XrayOptions
	return importer.Node{Outbound: p.Outbound, Raw: strings.TrimSpace(raw), Ignored: p.Ignored}
}
