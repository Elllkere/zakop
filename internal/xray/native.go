package xray

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
)

// Keep untrusted field values (in particular credentials) out of diagnostics.
var fieldName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,47}$`)

func decodeJSON(raw string, dst any) error {
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	if !json.Valid([]byte(raw)) {
		return fmt.Errorf("invalid JSON")
	}
	if err := d.Decode(dst); err != nil {
		if key, ok := strings.CutPrefix(err.Error(), `json: unknown field "`); ok {
			if key = strings.TrimSuffix(key, `"`); fieldName.MatchString(key) {
				return fmt.Errorf("unsupported field %s", key)
			}
		}
		if t, ok := err.(*json.UnmarshalTypeError); ok && t.Field != "" {
			return fmt.Errorf("invalid value for %s", t.Field)
		}
		return fmt.Errorf("invalid JSON field type")
	}
	return nil
}

func checkKeys(path string, obj object, allowed string) error {
	for k := range obj {
		if k == "" || !fieldName.MatchString(k) {
			return fmt.Errorf("unknown %s parameter", path)
		}
		if !strings.Contains(" "+allowed+" ", " "+k+" ") {
			return fmt.Errorf("unsupported %s.%s", path, k)
		}
	}
	return nil
}

// Xray accepts both plain JSON integers and "from-to" strings.
var rangePattern = regexp.MustCompile(`^(-?[0-9]+)(?:-(-?[0-9]+))?$`)

func rangeBounds(value any) (int64, int64, bool) {
	var text string
	switch v := value.(type) {
	case string:
		text = v
	case json.Number:
		text = v.String()
	default:
		return 0, 0, false
	}
	if text == "" {
		return 0, 0, true
	}
	parts := rangePattern.FindStringSubmatch(text)
	if parts == nil {
		return 0, 0, false
	}
	if parts[2] == "" {
		parts[2] = parts[1]
	}
	a, e1 := strconv.ParseInt(parts[1], 10, 32)
	b, e2 := strconv.ParseInt(parts[2], 10, 32)
	return min(a, b), max(a, b), e1 == nil && e2 == nil
}

func validateExtra(extra object) error {
	if err := checkKeys("XHTTP extra", extra, "headers xPaddingBytes xPaddingObfsMode xPaddingKey xPaddingHeader xPaddingPlacement xPaddingMethod uplinkHTTPMethod sessionIDPlacement sessionIDKey sessionIDTable sessionIDLength seqPlacement seqKey uplinkDataPlacement uplinkDataKey uplinkChunkSize noGRPCHeader noSSEHeader scMaxEachPostBytes scMinPostsIntervalMs scMaxBufferedPosts scStreamUpServerSecs serverMaxHeaderBytes xmux"); err != nil {
		return err
	}
	if headers, ok := extra["headers"]; ok {
		h, ok := headers.(object)
		if !ok {
			return fmt.Errorf("XHTTP headers must be an object")
		}
		for k, v := range h {
			if _, ok := v.(string); !ok || strings.EqualFold(k, "host") {
				return fmt.Errorf("XHTTP headers require strings and cannot include Host")
			}
		}
	}
	if value, ok := extra["xmux"]; ok {
		x, ok := value.(object)
		if !ok {
			return fmt.Errorf("XHTTP xmux must be an object")
		}
		if err := checkKeys("xmux", x, "maxConcurrency maxConnections cMaxReuseTimes hMaxRequestTimes hMaxReusableSecs hKeepAlivePeriod"); err != nil {
			return err
		}
		for k, v := range x {
			if k == "hKeepAlivePeriod" {
				n, ok := v.(json.Number)
				if !ok {
					return fmt.Errorf("xmux.hKeepAlivePeriod requires an integer")
				}
				if _, err := n.Int64(); err != nil {
					return fmt.Errorf("xmux.hKeepAlivePeriod requires an integer")
				}
			} else if _, _, ok := rangeBounds(v); !ok {
				return fmt.Errorf("invalid xmux.%s range", k)
			}
		}
		_, concurrency, _ := rangeBounds(x["maxConcurrency"])
		_, connections, _ := rangeBounds(x["maxConnections"])
		if concurrency > 0 && connections > 0 {
			return fmt.Errorf("xmux.maxConnections conflicts with maxConcurrency")
		}
	}
	return nil
}

func compact(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// Decode into the same restricted profile used for share links. Never splice
// subscription outbounds, sockopts, inbound listeners or routing scripts into Xray.
type nativeEndpoint struct {
	Address                                string
	Port                                   int
	ID, Encryption, Flow, Password, Method string
	Version, Level                         int
	Email                                  string
	Users, Vnext, Servers                  []nativeEndpoint
}
type tcpSettings struct{ Header *struct{ Type string } }

// Do not accept routing marks, interfaces, dialerProxy or arbitrary sockopts.
type nativeSocket struct {
	TCPUserTimeout       *int32 `json:"tcpUserTimeout,omitempty"`
	TCPFastOpen          *bool  `json:"tcpFastOpen,omitempty"`
	TCPKeepAliveIdle     *int32 `json:"tcpKeepAliveIdle,omitempty"`
	TCPKeepAliveInterval *int32 `json:"tcpKeepAliveInterval,omitempty"`
	// Go TCP sockets already use TCP_NODELAY. Xray has no switch for disabling it.
	TCPNoDelay *bool `json:"tcpNoDelay,omitempty"`
}

type nativeStream struct {
	Sockopt                   json.RawMessage
	Network, Method, Security string
	TLSSettings               *struct {
		ServerName, Fingerprint, MinVersion, MaxVersion                         string
		CipherSuites, ECHConfigList, PinnedPeerCertSha256, VerifyPeerCertByName string
		ALPN                                                                    []string
		AllowInsecure, RejectUnknownSNI                                         bool
	}
	RealitySettings *struct {
		ServerName, Fingerprint, PublicKey, Password, ShortID, SpiderX, MLDSA65Verify string
		Show                                                                          bool
	}
	XHTTPSettings, SplitHTTPSettings object
	WSSettings                       *struct {
		Path, Host string
		Headers    map[string]string
	}
	HTTPUpgradeSettings *struct{ Path, Host string }
	GRPCSettings        *struct {
		ServiceName, Authority string
		Mode, MultiMode        *bool
	}
	TCPSettings, RawSettings *tcpSettings
	HysteriaSettings         *struct {
		Version int
		Auth    string
	}
	FinalMask json.RawMessage
}
type nativeOutbound struct {
	Tag, Protocol  string
	Settings       nativeEndpoint
	StreamSettings nativeStream
	Mux            *struct {
		Enabled                      bool
		Concurrency, XUDPConcurrency int
		XUDPProxyUDP443              string
	}
}

func buildNative(raw json.RawMessage, tag string) (importer.Profile, object, error) {
	var n nativeOutbound
	var p importer.Profile
	if err := decodeJSON(string(raw), &n); err != nil {
		return p, nil, err
	}
	o, err := n.profile()
	if err != nil {
		return p, nil, err
	}
	p = importer.StoredProfile(o)
	out, err := buildOutbound(&p, tag)
	if err != nil {
		return p, nil, err
	}
	if sock := n.StreamSettings.Sockopt; len(sock) > 0 && string(sock) != "null" {
		var options nativeSocket
		if err := decodeJSON(string(sock), &options); err != nil {
			return p, nil, fmt.Errorf("sockopt: %w", err)
		}
		if options.TCPNoDelay != nil && !*options.TCPNoDelay {
			return p, nil, fmt.Errorf("unsupported sockopt.tcpNoDelay=false")
		}
		options.TCPNoDelay = nil
		out["streamSettings"].(object)["sockopt"] = options
		// The ordinary URI editor cannot represent socket settings. Preserve
		// the original profile in the JSON editor for standalone imports.
		p.Outbound = config.Outbound{Enabled: true, Type: "xray", Label: n.Tag, XrayProfile: compact(raw)}
	} else {
		p.Outbound.Xray = p.XrayOptions
	}
	return p, out, nil
}

func (n nativeOutbound) profile() (config.Outbound, error) {
	var o config.Outbound
	switch strings.ToLower(n.Protocol) {
	case "vless", "trojan", "hysteria", "hysteria2", "shadowsocks":
	case "freedom", "blackhole", "loopback", "dns":
		return o, fmt.Errorf("balancer member must be a proxy")
	default:
		if fieldName.MatchString(n.Protocol) {
			return o, fmt.Errorf("unsupported Xray outbound protocol %s", n.Protocol)
		}
		return o, fmt.Errorf("unsupported Xray outbound protocol")
	}
	if n.Mux != nil && n.Mux.Enabled {
		return o, fmt.Errorf("outbound mux is unsupported (use XHTTP xmux)")
	}
	s, st := n.Settings, n.StreamSettings
	o.Enabled, o.Type, o.Label = true, strings.ToLower(n.Protocol), n.Tag
	if len(s.Vnext)+len(s.Servers) > 0 {
		if len(s.Vnext)+len(s.Servers) != 1 || s.Address != "" {
			return o, fmt.Errorf("expected one server per outbound")
		}
		if len(s.Vnext) > 0 {
			s = s.Vnext[0]
		} else {
			s = s.Servers[0]
		}
	}
	o.Server, o.Port = s.Address, s.Port
	if len(s.Users) > 0 {
		if len(s.Users) != 1 || s.ID != "" {
			return o, fmt.Errorf("expected one user per outbound")
		}
		s = s.Users[0]
	}
	if s.Level != 0 {
		return o, fmt.Errorf("custom user level is unsupported")
	}
	o.UUID, o.Flow, o.Password, o.Method = s.ID, s.Flow, s.Password, s.Method
	o.Xray.Encryption = s.Encryption
	o, err := applyStream(o, st, s.Version)
	if err != nil {
		return o, err
	}
	return o, nil
}

func applyStream(o config.Outbound, st nativeStream, version int) (config.Outbound, error) {
	if st.Method != "" {
		if st.Network != "" && !strings.EqualFold(st.Method, st.Network) {
			return o, fmt.Errorf("conflicting stream method and network")
		}
		st.Network = st.Method
	}
	x := &o.Xray
	if len(st.FinalMask) > 0 && string(st.FinalMask) != "null" {
		x.FinalMask = string(st.FinalMask)
	}
	switch strings.ToLower(st.Security) {
	case "", "none":
	case "tls":
		o.TLS = true
		if t := st.TLSSettings; t != nil {
			if t.RejectUnknownSNI {
				return o, fmt.Errorf("rejectUnknownSNI is a server setting")
			}
			o.ServerName, o.UTLSFingerprint, o.ALPN, o.Insecure = t.ServerName, t.Fingerprint, t.ALPN, t.AllowInsecure
			o.TLSMinVersion, o.TLSMaxVersion = t.MinVersion, t.MaxVersion
			if t.CipherSuites != "" {
				o.TLSCipherSuites = strings.Split(t.CipherSuites, ":")
			}
			x.ECH, x.Pin, x.VerifyName = t.ECHConfigList, t.PinnedPeerCertSha256, t.VerifyPeerCertByName
		}
		st.TLSSettings = nil
	case "reality":
		r := st.RealitySettings
		if r == nil || r.Show {
			return o, fmt.Errorf("missing REALITY settings or unsafe show=true")
		}
		o.TLS, o.Reality = true, true
		o.ServerName, o.UTLSFingerprint, o.RealityShortID = r.ServerName, r.Fingerprint, r.ShortID
		o.RealityPublicKey = r.PublicKey
		if r.Password != "" {
			if r.PublicKey != "" && r.PublicKey != r.Password {
				return o, fmt.Errorf("conflicting REALITY keys")
			}
			o.RealityPublicKey = r.Password
		}
		x.SpiderX, x.MLDSA = r.SpiderX, r.MLDSA65Verify
		st.RealitySettings = nil
	default:
		return o, fmt.Errorf("unsupported stream security")
	}
	if st.TLSSettings != nil || st.RealitySettings != nil {
		return o, fmt.Errorf("security and stream settings disagree")
	}
	switch strings.ToLower(st.Network) {
	case "", "tcp", "raw":
		for _, tcp := range []*tcpSettings{st.TCPSettings, st.RawSettings} {
			if tcp != nil && tcp.Header != nil && tcp.Header.Type != "none" {
				return o, fmt.Errorf("unsupported TCP header")
			}
		}
		st.TCPSettings, st.RawSettings = nil, nil
	case "xhttp", "splithttp":
		o.Transport = "xhttp"
		settings := st.XHTTPSettings
		if settings == nil {
			settings = st.SplitHTTPSettings
			st.SplitHTTPSettings = nil
		}
		st.XHTTPSettings = nil
		for k, target := range map[string]*string{"host": &x.Host, "path": &x.Path, "mode": &x.Mode} {
			if value, ok := settings[k]; ok {
				str, ok := value.(string)
				if !ok {
					return o, fmt.Errorf("invalid XHTTP %s", k)
				}
				*target = str
				delete(settings, k)
			}
		}
		if extra, ok := settings["extra"]; ok {
			if len(settings) != 1 {
				return o, fmt.Errorf("XHTTP extra would override sibling options")
			}
			if text, ok := extra.(string); ok {
				x.Extra = text
			} else {
				x.Extra = compact(extra)
			}
		} else if len(settings) > 0 {
			x.Extra = compact(settings)
		}
	case "ws":
		o.Transport = "ws"
		if w := st.WSSettings; w != nil {
			o.WSHost, o.WSPath = w.Host, w.Path
			for k, v := range w.Headers {
				if !strings.EqualFold(k, "host") || (o.WSHost != "" && o.WSHost != v) {
					return o, fmt.Errorf("unsupported WebSocket header")
				}
				o.WSHost = v
			}
			st.WSSettings = nil
		}
	case "grpc":
		o.Transport = "grpc"
		if g := st.GRPCSettings; g != nil {
			o.GRPCServiceName, x.Authority = g.ServiceName, g.Authority
			if g.Mode != nil {
				if g.MultiMode != nil && *g.MultiMode != *g.Mode {
					return o, fmt.Errorf("conflicting gRPC mode and multiMode")
				}
				g.MultiMode = g.Mode
			}
			if g.MultiMode != nil && *g.MultiMode {
				x.Mode = "multi"
			}
			st.GRPCSettings = nil
		}
	case "httpupgrade":
		o.Transport = "httpupgrade"
		if h := st.HTTPUpgradeSettings; h != nil {
			o.HTTPUpgradeHost, o.HTTPPath = h.Host, h.Path
			st.HTTPUpgradeSettings = nil
		}
	case "hysteria", "hysteria2":
		h := st.HysteriaSettings
		if (o.Type != "hysteria" && o.Type != "hysteria2") || h == nil || h.Version != 2 || (version != 0 && version != 2) || !o.TLS {
			return o, fmt.Errorf("Hysteria2 requires version 2 and TLS")
		}
		o.Type, o.Password = "hysteria2", h.Auth
		st.HysteriaSettings = nil
	default:
		return o, fmt.Errorf("unsupported stream network")
	}
	if st.WSSettings != nil || st.GRPCSettings != nil || st.HTTPUpgradeSettings != nil || st.HysteriaSettings != nil || st.TCPSettings != nil || st.RawSettings != nil || st.XHTTPSettings != nil || st.SplitHTTPSettings != nil {
		return o, fmt.Errorf("network and transport settings disagree")
	}
	return o, nil
}

// Xray dereferences the download destination and expects XHTTP protocol
// settings at dial time. Rebuild the stream from known fields only.
func downloadStream(value any, parent *importer.Profile) (object, error) {
	var d struct {
		Address string
		Port    int
		nativeStream
	}
	if err := decodeJSON(compact(value), &d); err != nil {
		return nil, err
	}
	if ip, err := netip.ParseAddr(d.Address); (err != nil || !ip.Is4()) && !resolverHostname(strings.ToLower(d.Address)) {
		return nil, fmt.Errorf("expected an IPv4 address or host name")
	}
	if d.Port < 1 || d.Port > 65535 {
		return nil, fmt.Errorf("expected port 1-65535")
	}
	if len(d.Sockopt) > 0 {
		return nil, fmt.Errorf("unsupported downloadSettings.sockopt")
	}
	o, err := applyStream(config.Outbound{}, d.nativeStream, 0)
	if err != nil {
		return nil, err
	}
	if o.Transport != "xhttp" {
		return nil, fmt.Errorf("network must be xhttp")
	}
	if o.Insecure {
		return nil, fmt.Errorf("Xray no longer supports allowInsecure")
	}
	p := importer.StoredProfile(o)
	stream, err := streamSettings(&p, false)
	if err != nil {
		return nil, err
	}
	parent.Ignored = joinIgnored(parent.Ignored, p.Ignored)
	stream["address"], stream["port"] = d.Address, d.Port
	return stream, nil
}
