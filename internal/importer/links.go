package importer

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/elllkere/zakop/internal/config"
)

type Node struct {
	Outbound config.Outbound
	Raw      string
	Ignored  string
}

// Profile keeps transport extensions outside the legacy sing-box UCI format.
// Never persist the original subscription URI just to retain these fields.
type Profile struct {
	Outbound config.Outbound
	config.XrayOptions
	Ignored string
}

func StoredProfile(o config.Outbound) Profile {
	return Profile{Outbound: o, XrayOptions: o.Xray}
}

func SubscriptionLinks(data string) []string {
	var links []string
	for _, line := range strings.Split(SubscriptionText(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") && strings.Contains(line, "://") {
			links = append(links, line)
		}
	}
	return links
}

// ParseWith reports numbered issues without exposing links or credentials.
func ParseWith(data string, parse func(string) (Node, error)) ([]Node, string, error) {
	var nodes []Node
	var issues []string
	skipped, partial := 0, 0
	for i, raw := range SubscriptionLinks(data) {
		node, err := parse(raw)
		if err != nil {
			skipped++
			if len(issues) < 8 {
				issues = append(issues, fmt.Sprintf("#%d: %s", i+1, err))
			}
			continue
		}
		if node.Ignored != "" {
			partial++
			if len(issues) < 8 {
				issues = append(issues, fmt.Sprintf("#%d: ignored %s", i+1, node.Ignored))
			}
		}
		nodes = append(nodes, node)
	}
	var warning string
	if skipped+partial > 0 {
		warning = fmt.Sprintf("Skipped %d", skipped)
		if partial > 0 {
			warning += fmt.Sprintf(", partially imported %d", partial)
		}
		warning += ": " + strings.Join(issues, "; ")
		if len(nodes) == 0 {
			return nil, "", fmt.Errorf("no supported nodes parsed. %s", warning)
		}
	}
	if len(nodes) == 0 {
		return nil, "", fmt.Errorf("no supported nodes found")
	}
	return nodes, warning, nil
}

func ParseProfile(raw string) (Profile, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		return Profile{}, fmt.Errorf("invalid link")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return Profile{}, fmt.Errorf("invalid query encoding")
	}
	for _, key := range []string{"type", "security", "mode", "fm", "finalmask", "finalMask", "quicParams", "extra", "encryption"} {
		if len(q[key]) > 1 {
			return Profile{}, fmt.Errorf("duplicate %s parameter", key)
		}
	}
	var out config.Outbound
	switch strings.ToLower(u.Scheme) {
	case "vless":
		out, err = parseVLESS(u, q)
	case "hysteria2", "hy2":
		out, err = parseHysteria2(u, q)
	case "ss":
		if q.Get("plugin") != "" {
			return Profile{}, fmt.Errorf("Shadowsocks plugins unsupported")
		}
		out, err = parseShadowsocks(raw)
		if err != nil {
			return Profile{}, fmt.Errorf("invalid Shadowsocks link")
		}
	case "trojan":
		out, err = parseTrojan(u, q)
	case "vmess", "tuic", "wg", "wireguard", "socks", "socks5", "ssr":
		return Profile{}, fmt.Errorf("unsupported import scheme %s", u.Scheme)
	default:
		return Profile{}, fmt.Errorf("unsupported import scheme")
	}
	if err != nil {
		return Profile{}, fmt.Errorf("%s: %w", u.Scheme, err)
	}
	p := Profile{Outbound: out}
	p.FinalMask = extensionJSON(takeQuery(q, "fm", "finalmask", "finalMask"))
	if out.Type == "hysteria2" {
		if v := takeQuery(q, "quicParams"); v != "" {
			if p.FinalMask != "" {
				return Profile{}, fmt.Errorf("conflicting fm and quicParams")
			}
			p.FinalMask = `{"quicParams":` + extensionJSON(v) + "}"
		}
	}
	if out.Type != "vless" && out.Type != "trojan" {
		return finishProfile(p, q)
	}
	switch strings.ToLower(takeQuery(q, "security")) {
	case "", "none", "tls":
	case "reality":
		if out.Type != "vless" {
			return Profile{}, fmt.Errorf("Trojan REALITY import unsupported")
		}
	default:
		return Profile{}, fmt.Errorf("unsupported security")
	}
	if header := takeQuery(q, "headerType"); header != "" && header != "none" {
		return Profile{}, fmt.Errorf("unsupported headerType")
	}
	if out.Type == "vless" {
		p.Encryption = takeQuery(q, "encryption")
		p.SpiderX, p.MLDSA = takeQuery(q, "spx"), takeQuery(q, "pqv")
	}
	p.ECH, p.Pin, p.VerifyName = takeQuery(q, "ech"), takeQuery(q, "pcs"), takeQuery(q, "vcn")
	if (p.ECH != "" || p.Pin != "" || p.VerifyName != "") && (!out.TLS || out.Reality) {
		return Profile{}, fmt.Errorf("ech/pcs/vcn require TLS")
	}
	if (p.MLDSA != "" || p.SpiderX != "") && !out.Reality {
		return Profile{}, fmt.Errorf("pqv/spx require REALITY")
	}
	p.Mode, p.Authority = takeQuery(q, "mode"), takeQuery(q, "authority")
	p.Extra = extensionJSON(takeQuery(q, "extra"))
	switch out.Transport {
	case "xhttp":
		p.Host, p.Path = takeQuery(q, "host"), takeQuery(q, "path")
		switch p.Mode {
		case "", "auto", "packet-up", "stream-up", "stream-one":
		default:
			return Profile{}, fmt.Errorf("invalid XHTTP mode")
		}
	case "grpc":
		if p.Mode != "" && p.Mode != "gun" && p.Mode != "multi" {
			return Profile{}, fmt.Errorf("invalid gRPC mode")
		}
	case "", "tcp", "ws", "http", "httpupgrade", "quic":
		if p.Mode != "" {
			return Profile{}, fmt.Errorf("unexpected transport mode")
		}
	default:
		return Profile{}, fmt.Errorf("unsupported transport")
	}
	if (p.Extra != "" && out.Transport != "xhttp") || (p.Authority != "" && out.Transport != "grpc") {
		return Profile{}, fmt.Errorf("unexpected transport parameter (extra/authority)")
	}
	return finishProfile(p, q)
}

// Report simple extension names, never values, token-like or private keys.
var optionName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,31}$`)
var privateOption = regexp.MustCompile(`(?i)secret|token|key|auth|private|pass|uuid|credential|cookie|session|signature`)

func finishProfile(p Profile, q url.Values) (Profile, error) {
	var ignored []string
	for key, values := range q {
		if strings.TrimSpace(strings.Join(values, "")) == "" {
			continue
		}
		switch strings.ToLower(key) {
		case "pinsha256", "pin_sha256", "pcs", "vcn", "cert", "cert_sha256":
			return Profile{}, fmt.Errorf("unsupported certificate verification parameter")
		case "fragment", "fragmentation", "finalmask":
			return Profile{}, fmt.Errorf("unsupported fragmentation parameter")
		case "mux", "xudp", "ed", "eh", "mport", "hopinterval", "alpn", "tfo", "flow", "host", "path", "servicename", "sni", "fp", "congestion", "udp", "udp-over-tcp", "support-x25519mlkem768":
			ignored = append(ignored, strings.ToLower(key))
		default:
			if optionName.MatchString(key) && !privateOption.MatchString(key) {
				ignored = append(ignored, key)
			} else {
				ignored = append(ignored, "unknown")
			}
		}
	}
	sort.Strings(ignored)
	p.Ignored = strings.Join(slices.Compact(ignored), ", ")
	return p, nil
}

func parseVLESS(u *url.URL, q url.Values) (config.Outbound, error) {
	server, port, err := serverPort(u)
	if err != nil {
		return config.Outbound{}, err
	}
	uuid := strings.TrimSpace(u.User.Username())
	if uuid == "" {
		return config.Outbound{}, fmt.Errorf("uuid is required")
	}

	out := config.Outbound{
		Enabled:        true,
		Type:           "vless",
		Label:          linkLabel(u, server),
		Server:         server,
		Port:           port,
		UUID:           uuid,
		Flow:           takeQuery(q, "flow"),
		ServerName:     takeQuery(q, "sni", "serverName", "servername", "peer"),
		PacketEncoding: takeQuery(q, "packetEncoding", "packet_encoding"),
	}
	security := strings.ToLower(strings.TrimSpace(q.Get("security")))
	out.TLS = parseBool(takeQuery(q, "tls")) || security == "tls" || security == "reality"
	out.Reality = parseBool(takeQuery(q, "reality")) || security == "reality"
	if out.Reality {
		// 3x-ui exports this client hint alongside fp. Xray REALITY has
		// no separate switch for it. Keep the requested fingerprint.
		delete(q, "support-x25519mlkem768")
	}
	out.RealityPublicKey = takeQuery(q, "pbk", "publicKey", "public_key", "reality_public_key")
	out.RealityShortID = takeQuery(q, "sid", "shortId", "short_id", "reality_short_id")
	out.UTLSFingerprint = takeQuery(q, "fp", "fingerprint", "utls", "utls_fingerprint")
	out.ALPN = splitCSV(takeQuery(q, "alpn"))
	out.Insecure = parseBool(takeQuery(q, "allowInsecure", "allow_insecure", "insecure"))
	applyTransport(&out, q)
	return out, nil
}

func parseHysteria2(u *url.URL, q url.Values) (config.Outbound, error) {
	server, port, err := serverPort(u)
	if err != nil {
		return config.Outbound{}, err
	}
	password := strings.TrimSpace(u.User.Username())
	if password == "" {
		password = takeQuery(q, "password", "auth")
	}
	if password == "" {
		return config.Outbound{}, fmt.Errorf("password is required")
	}

	switch strings.ToLower(takeQuery(q, "security")) {
	case "", "tls":
	default:
		return config.Outbound{}, fmt.Errorf("Hysteria2 requires TLS")
	}
	out := config.Outbound{
		Enabled:              true,
		Type:                 "hysteria2",
		Label:                linkLabel(u, server),
		Server:               server,
		Port:                 port,
		Password:             password,
		ServerName:           takeQuery(q, "sni", "serverName", "servername", "peer"),
		Insecure:             parseBool(takeQuery(q, "insecure", "allowInsecure", "allow_insecure")),
		UTLSFingerprint:      takeQuery(q, "fp", "fingerprint", "utls", "utls_fingerprint"),
		ALPN:                 splitCSV(takeQuery(q, "alpn")),
		HysteriaObfsType:     takeQuery(q, "obfs", "obfs_type", "obfs-type"),
		HysteriaObfsPassword: takeQuery(q, "obfs-password", "obfs_password"),
	}
	for _, rate := range []struct {
		key, alias string
		value      *int
	}{{"upmbps", "up_mbps", &out.HysteriaUpMbps}, {"downmbps", "down_mbps", &out.HysteriaDownMbps}} {
		if v := takeQuery(q, rate.key, rate.alias); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return config.Outbound{}, fmt.Errorf("invalid Hysteria2 bandwidth")
			}
			*rate.value = n
		}
	}
	return out, nil
}

func parseTrojan(u *url.URL, q url.Values) (config.Outbound, error) {
	server, port, err := serverPort(u)
	if err != nil {
		return config.Outbound{}, err
	}
	password := strings.TrimSpace(u.User.Username())
	if password == "" {
		return config.Outbound{}, fmt.Errorf("password is required")
	}

	security := strings.ToLower(strings.TrimSpace(q.Get("security")))
	out := config.Outbound{
		Enabled:    true,
		Type:       "trojan",
		Label:      linkLabel(u, server),
		Server:     server,
		Port:       port,
		Password:   password,
		TLS:        security != "none",
		ServerName: takeQuery(q, "sni", "serverName", "servername", "peer"),
		Insecure:   parseBool(takeQuery(q, "allowInsecure", "allow_insecure", "insecure")),
		ALPN:       splitCSV(takeQuery(q, "alpn")),
	}
	out.UTLSFingerprint = takeQuery(q, "fp", "fingerprint", "utls", "utls_fingerprint")
	applyTransport(&out, q)
	return out, nil
}

func parseShadowsocks(raw string) (config.Outbound, error) {
	withoutScheme := strings.TrimPrefix(raw, "ss://")
	fragment := ""
	if i := strings.IndexByte(withoutScheme, '#'); i >= 0 {
		fragment = withoutScheme[i+1:]
		withoutScheme = withoutScheme[:i]
	}
	if i := strings.IndexByte(withoutScheme, '?'); i >= 0 {
		withoutScheme = withoutScheme[:i]
	}

	if strings.Contains(withoutScheme, "@") {
		u, err := url.Parse(raw)
		if err != nil {
			return config.Outbound{}, err
		}
		server, port, err := serverPort(u)
		if err != nil {
			return config.Outbound{}, err
		}
		// SIP002 allows percent-encoded credentials (including SS2022 keys)
		// or a single base64-encoded userinfo field.
		method := u.User.Username()
		password, ok := u.User.Password()
		if !ok {
			decoded, _ := decodeBase64Loose(method)
			method, password, ok = strings.Cut(decoded, ":")
		}
		if !ok {
			return config.Outbound{}, fmt.Errorf("method and password are required")
		}
		return config.Outbound{
			Enabled:  true,
			Type:     "shadowsocks",
			Label:    linkLabel(u, server),
			Server:   server,
			Port:     port,
			Method:   method,
			Password: password,
		}, nil
	}

	decoded, ok := decodeBase64Loose(withoutScheme)
	if !ok {
		return config.Outbound{}, fmt.Errorf("invalid SIP002 payload")
	}
	methodPassword, hostPort, ok := strings.Cut(decoded, "@")
	if !ok {
		return config.Outbound{}, fmt.Errorf("server address is required")
	}
	method, password, ok := strings.Cut(methodPassword, ":")
	if !ok {
		return config.Outbound{}, fmt.Errorf("method and password are required")
	}
	host, portText, err := net.SplitHostPort(hostPort)
	if err != nil {
		return config.Outbound{}, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return config.Outbound{}, fmt.Errorf("invalid port %q", portText)
	}
	if decodedFragment, err := url.QueryUnescape(fragment); err == nil {
		fragment = decodedFragment
	}
	return config.Outbound{
		Enabled:  true,
		Type:     "shadowsocks",
		Label:    firstNonEmpty(strings.TrimSpace(fragment), host),
		Server:   strings.Trim(host, "[]"),
		Port:     port,
		Method:   method,
		Password: password,
	}, nil
}

func applyTransport(out *config.Outbound, q url.Values) {
	network := strings.ToLower(takeQuery(q, "type", "network", "transport"))
	switch network {
	case "", "tcp", "raw":
		if network != "" {
			out.Transport = "tcp"
		}
	case "ws", "websocket":
		out.Transport = "ws"
		out.WSHost = takeQuery(q, "host")
		out.WSPath = takeQuery(q, "path")
	case "grpc":
		out.Transport = "grpc"
		out.GRPCServiceName = takeQuery(q, "serviceName", "service_name", "grpc_service_name")
	case "http":
		out.Transport = "http"
		out.HTTPHost = splitCSV(takeQuery(q, "host"))
		out.HTTPPath = takeQuery(q, "path")
	case "httpupgrade":
		out.Transport = "httpupgrade"
		out.HTTPUpgradeHost = takeQuery(q, "host")
		out.HTTPPath = takeQuery(q, "path")
	case "xhttp", "splithttp":
		out.Transport = "xhttp"
	default:
		out.Transport = network
	}
}

func extensionJSON(raw string) string {
	if raw == "" || json.Valid([]byte(raw)) {
		return raw
	}
	if text, err := url.PathUnescape(raw); err == nil && json.Valid([]byte(text)) {
		return text
	}
	if text, ok := decodeBase64Loose(raw); ok && json.Valid([]byte(text)) {
		return text
	}
	return raw
}

func SubscriptionText(text string) string {
	text = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "\ufeff"))
	if strings.Contains(text, "://") {
		return text
	}
	compact := strings.Join(strings.Fields(text), "")
	if decoded, ok := decodeBase64Loose(compact); ok && (strings.Contains(decoded, "://") || strings.HasPrefix(strings.TrimSpace(decoded), "{") || strings.HasPrefix(strings.TrimSpace(decoded), "[")) {
		return decoded
	}
	return text
}

func decodeBase64Loose(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	encodings := []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	}
	for _, enc := range encodings {
		if out, err := enc.DecodeString(s); err == nil {
			return string(out), true
		}
	}
	if m := len(s) % 4; m != 0 {
		padded := s + strings.Repeat("=", 4-m)
		for _, enc := range []*base64.Encoding{base64.URLEncoding, base64.StdEncoding} {
			if out, err := enc.DecodeString(padded); err == nil {
				return string(out), true
			}
		}
	}
	return "", false
}

// Single decimal tokens are subscription placeholders, not remote hosts.
func NumericServer(host string) bool {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	return host != "" && strings.Trim(host, "0123456789") == ""
}

func serverPort(u *url.URL) (string, int, error) {
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return "", 0, fmt.Errorf("server is required")
	}
	portText := u.Port()
	if portText == "" {
		return "", 0, fmt.Errorf("port is required")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, fmt.Errorf("invalid port")
	}
	return host, port, nil
}

func linkLabel(u *url.URL, fallback string) string {
	label := strings.TrimSpace(u.Fragment)
	if label == "" && u.RawFragment != "" {
		label = strings.TrimSpace(u.RawFragment)
	}
	if decoded, err := url.QueryUnescape(label); err == nil {
		label = decoded
	}
	return firstNonEmpty(label, fallback)
}

// Consume only the value actually used so finishProfile can report omissions.
func takeQuery(q url.Values, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(q.Get(key)); value != "" {
			q[key] = q[key][1:]
			return value
		}
	}
	return ""
}

func splitCSV(value string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func parseBool(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
