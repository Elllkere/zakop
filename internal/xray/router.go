package xray

import (
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
	"github.com/elllkere/zakop/internal/proxyroute"
	"github.com/elllkere/zakop/internal/ruleengine"
)

type Router struct {
	Burst           *burstConfig `json:"burstObservatory,omitempty"`
	groups          []config.OutboundPool
	probeOwner      string
	ProbeWarnings   map[string]ProbeWarning `json:"-"`
	BlockedProfiles []string                `json:"-"`
	API             object                  `json:"api,omitempty"`
	Log             object                  `json:"log"`
	DNS             object                  `json:"dns,omitempty"`
	FakeDNS         []object                `json:"fakedns,omitempty"`
	Inbounds        []object                `json:"inbounds"`
	Outbounds       []object                `json:"outbounds"`
	Routing         object                  `json:"routing"`
}

// Only materialize profiles the running service can actually use. Keeping
// every target and its inbound in UCI order preserves nft's port assignments.
// One-shot tests and updates build their own clients from the original UCI.
func runtimeTags(cfg config.Config, rules []config.Rule) map[string]bool {
	tags := map[string]bool{}
	if cfg.Main.RealDNSMode == "proxy" {
		tags[cfg.Main.RealDNSOutbound] = true
	}
	if cfg.Main.RoutingMode == "global" {
		tags[cfg.EnabledCustomOutbounds()[0].Tag] = true
	} else {
		for _, rule := range rules {
			if rule.Enabled && rule.Action == "proxy" {
				tags[rule.Outbound] = true
			}
		}
	}
	for _, client := range cfg.Clients {
		if client.Policy == "proxy" {
			tags[client.Outbound] = true
		}
	}
	// The pool manager probes all configured pools, even before selection.
	for _, pool := range cfg.OutboundPools {
		for _, member := range pool.Outbounds {
			tags[member] = true
		}
	}
	return tags
}

// Compatibility preserves string errors for unusable profiles. Structured
// notices are advisory only. Validate inactive groups in isolation, just as
// the temporary URL test does, so they cannot supply the running pingConfig.
func Compatibility(nodes []config.Outbound, cfg config.Config) map[string]any {
	result := map[string]any{}
	var required map[string]bool
	if cfg.Main.Enabled {
		required = runtimeTags(cfg, cfg.EffectiveRules())
	}
	var active Router
	active.Routing = object{}
	for _, o := range nodes {
		if o.Type != "balancer" {
			if err := ValidateProfile(o); err != nil {
				result[o.Tag] = err.Error()
			}
			continue
		}
		doc := &active
		if !required[o.Tag] {
			doc = &Router{Routing: object{}}
		}
		if err := doc.addGroup(o, o.Tag); err != nil {
			result[o.Tag] = err.Error()
		} else if note, ok := doc.ProbeWarnings[o.Tag]; ok {
			result[o.Tag] = note
		}
	}
	return result
}

// BuildRouter shares the existing nft compiler's inbound numbering. Overrides
// bind original subscription profiles to concrete tags without editing UCI.
func BuildRouter(cfg config.Config, overrides map[string]importer.Profile, scriptPath string) (Router, []byte, error) {
	if !filepath.IsAbs(scriptPath) {
		return Router{}, nil, fmt.Errorf("Xray requires an absolute routing script path")
	}
	if err := ValidateRouter(cfg); err != nil {
		return Router{}, nil, err
	}
	r := Router{
		Log:     object{"loglevel": "warning"},
		Routing: object{"script": scriptPath},
		// Xray's implicit fallback is the first outbound, including on script errors.
		Outbounds: []object{{"tag": "blocked", "protocol": "blackhole"}},
	}
	rules := cfg.EffectiveRules()
	required := runtimeTags(cfg, rules)
	used := 0
	for _, o := range cfg.EnabledCustomOutbounds() {
		p, override := overrides[o.Tag]
		if override {
			used++
		} else {
			p = importer.StoredProfile(o)
		}
		out := object{"tag": o.Tag, "protocol": "blackhole"}
		if required[o.Tag] || override {
			var profile object
			var err error
			if p.Outbound.Type == "balancer" {
				err = r.addGroup(p.Outbound, o.Tag)
				if err == nil {
					continue
				}
			} else {
				profile, err = Outbound(p, o.Tag)
			}
			if err == nil {
				out = profile
			} else if override || (cfg.Main.RealDNSMode == "proxy" && cfg.Main.RealDNSOutbound == o.Tag) {
				// Explicit experiments must report failure. A required DNS
				// upstream cannot be replaced without changing DNS policy.
				return Router{}, nil, fmt.Errorf("outbound %q: %w", o.Tag, err)
			} else {
				r.BlockedProfiles = append(r.BlockedProfiles, o.Tag)
			}
		}
		r.Outbounds = append(r.Outbounds, out)
	}
	if used != len(overrides) {
		return Router{}, nil, fmt.Errorf("unknown Xray override tag")
	}

	targets := proxyroute.Targets(cfg)
	scoped, hasScoped := proxyroute.ClientFakeIPTarget(cfg, config.ClientRuleSources(rules), targets)
	if hasScoped {
		targets = append(targets, scoped)
	}
	for _, target := range targets {
		in := object{"tag": target.Inbound, "listen": "127.0.0.1", "port": target.Port, "protocol": "tunnel",
			"settings":       object{"network": "tcp,udp", "followRedirect": true},
			"streamSettings": object{"sockopt": object{"tproxy": "tproxy"}}}
		if cfg.Main.FakeIPEnabled {
			// Only restore FakeDNS. Never let SNI/Host change an nft IP decision.
			in["sniffing"] = object{"enabled": true, "destOverride": []string{"fakedns"}, "metadataOnly": true}
		}
		r.Inbounds = append(r.Inbounds, in)
	}
	dnsRoutes := r.addDNS(cfg)
	if err := r.addPools(cfg, dnsRoutes); err != nil {
		return Router{}, nil, err
	}
	cfg.OutboundPools = append(cfg.OutboundPools, r.groups...)
	return r, routingScript(cfg, targets, rules, dnsRoutes), nil
}

// Keep the TLS identity separate from the address used to open the socket.
// In particular, do not resolve dns.google through the service being started.
func realUpstream(m config.Main) config.DNSUpstream {
	u := m.DNSUpstream()
	if u.Protocol == "tls" || u.Protocol == "https" {
		u.Host = strings.ToLower(strings.TrimSuffix(u.Host, "."))
		if u.Host == "dns.google" {
			u.Host = "8.8.8.8"
		}
	}
	return u
}

func resolverHostname(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func ValidateRouter(cfg config.Config) error {
	if !cfg.Main.Enabled {
		return fmt.Errorf("Xray requires enabled configuration")
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	m := cfg.Main
	u := realUpstream(m)
	if u.Protocol == "https" && (u.TLSName == "" || strings.ContainsAny(u.TLSName, "/@?#:\\ \r\n\t") || strings.ContainsAny(u.Path, "#\r\n")) {
		return fmt.Errorf("invalid Xray DoH server name or path")
	}
	if ip := net.ParseIP(u.Host); ip != nil {
		if ip.To4() == nil {
			return fmt.Errorf("Xray real DNS does not support IPv6 upstream addresses")
		}
	} else if u.Protocol != "tls" && u.Protocol != "https" {
		return fmt.Errorf("Xray plain DNS requires an IPv4 upstream address")
	} else if !resolverHostname(u.Host) {
		return fmt.Errorf("invalid Xray DNS upstream hostname, use a hostname or IPv4 address without a URL path")
	}
	if u.Protocol == "tls" && u.TLSName == "" {
		return fmt.Errorf("Xray DoT requires real_dns_server_name")
	}
	if m.FakeIPEnabled {
		_, pool, err := net.ParseCIDR(m.FakeIPRange)
		if err != nil || len(pool.IP) != net.IPv4len {
			return fmt.Errorf("Xray requires IPv4 fakeip_range")
		}
		if ones, _ := pool.Mask.Size(); ones > 30 {
			return fmt.Errorf("Xray FakeDNS range too small")
		}
	} else if m.RoutingMode != "global" {
		for _, rule := range cfg.EffectiveRules() {
			if rule.Enabled && rule.Action == "proxy" && rule.DNSMode != "real_ip" && ruleengine.HasDomainIncludes(rule) {
				return fmt.Errorf("domain proxy rule %q requires fakeip_enabled", rule.Name)
			}
		}
	}
	count := len(cfg.ProxyTargetTags())
	if m.FakeIPEnabled && len(config.ClientRuleSources(cfg.EffectiveRules())) > 0 && count > 0 {
		count++
	}
	seen := map[int]bool{}
	for _, addr := range []string{m.DNSListen, m.CoreDNSFakeIPAddr(), m.CoreDNSRealDirectAddr(), m.CoreDNSRealProxyAddr()} {
		host, portText, _ := net.SplitHostPort(addr)
		port, err := strconv.Atoi(portText)
		if host != "127.0.0.1" || err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("Xray DNS listeners must use 127.0.0.1 and a valid port")
		}
		if seen[port] || (port >= m.TProxyPort && port < m.TProxyPort+count) {
			return fmt.Errorf("Xray listener conflict on port %d", port)
		}
		seen[port] = true
	}
	if len(cfg.OutboundPools) > 0 {
		checks, err := probes(cfg)
		if err != nil {
			return err
		}
		for port := checks[0].listen - 1; port <= checks[len(checks)-1].listen; port++ {
			if seen[port] || (port >= m.TProxyPort && port < m.TProxyPort+count) {
				return fmt.Errorf("Xray pool listener conflict on port %d", port)
			}
		}
	}
	for _, tag := range cfg.ProxyTargetTags() {
		if strings.HasPrefix(tag, memberPrefix) {
			return fmt.Errorf("reserved Xray member tag")
		}
		switch tag {
		case "zakop-fake", "zakop-real", "zakop-secure-proxy", "zakop-api", "zakop-dns-pool", "zakop-bootstrap":
			return fmt.Errorf("reserved Xray outbound tag %q", tag)
		}
	}
	return nil
}

// The real entries carry DNS wire packets to the configured resolver.
// Only its own hostname may need an independent bootstrap lookup.
func DNSProxyOutbound(cfg config.Config) string {
	proxy := cfg.Main.RealDNSOutbound
	if _, ok := proxyroute.Find(proxyroute.Targets(cfg), proxy); !ok {
		proxy = "blocked"
		if nodes := cfg.EnabledCustomOutbounds(); len(nodes) > 0 {
			proxy = nodes[0].Tag
		}
	}
	return proxy
}

func (r *Router) addDNS(cfg config.Config) map[string]string {
	m := cfg.Main
	u := realUpstream(m)
	bootstrap := net.ParseIP(u.Host) == nil
	routes := map[string]string{}
	tunnel := func(addr, tag, network, out string) {
		_, portText, _ := net.SplitHostPort(addr)
		port, _ := strconv.Atoi(portText)
		r.Inbounds = append(r.Inbounds, object{"tag": tag, "protocol": "tunnel", "listen": "127.0.0.1", "port": port,
			"settings": object{"address": u.Host, "port": u.Port, "network": network}})
		routes[tag] = out
	}
	if m.FakeIPEnabled {
		_, pool, _ := net.ParseCIDR(m.FakeIPRange)
		ones, _ := pool.Mask.Size()
		size := 1 << min(14, 31-ones)
		r.DNS = object{"servers": []string{"fakedns"}, "queryStrategy": "UseIPv4"}
		r.FakeDNS = []object{{"ipPool": pool.String(), "poolSize": size}}
		r.Outbounds = append(r.Outbounds, object{"tag": "zakop-fake", "protocol": "dns"})
		tunnel(m.CoreDNSFakeIPAddr(), "dns-fakeip-in", "tcp,udp", "zakop-fake")
	}
	if bootstrap {
		// Xray's real socket lookups skip FakeDNS. Keep FakeDNS first for LAN
		// lookups, including a LAN query for the resolver hostname itself.
		var servers []object
		reject := []string{"127.0.0.0/8", "0.0.0.0/8"}
		if m.FakeIPEnabled {
			servers = append(servers, object{"address": "fakedns", "domains": []string{"regexp:^.+$"}})
			reject = append(reject, m.FakeIPRange)
		}
		servers = append(servers, object{
			"address": "1.1.1.1", "port": 53, "tag": "dns-bootstrap-in",
			"domains": []string{"full:" + u.Host}, "unexpectedIPs": reject,
		})
		r.DNS = object{"servers": servers, "queryStrategy": "UseIPv4", "disableFallback": true}
		r.Outbounds = append(r.Outbounds, object{"tag": "zakop-bootstrap", "protocol": "freedom"})
		routes["dns-bootstrap-in"] = "zakop-bootstrap"
	}

	network := "tcp,udp"
	if u.Protocol != "udp" {
		network = "tcp"
	}
	proxy := DNSProxyOutbound(cfg)
	real := object{"tag": "zakop-real", "protocol": "freedom"}
	if u.Protocol == "tls" || u.Protocol == "https" {
		secure := func(tag, via string) object {
			stream := object{}
			out := object{"tag": tag, "protocol": "freedom", "streamSettings": stream}
			if u.Protocol == "https" {
				host := u.TLSName
				if u.Port != 443 {
					host = net.JoinHostPort(host, strconv.Itoa(u.Port))
				}
				out["protocol"] = "zakop-doh"
				out["settings"] = object{"url": "https://" + host + u.Path}
			} else {
				stream["security"] = "tls"
				stream["tlsSettings"] = object{"serverName": u.TLSName}
			}
			sockopt := object{}
			if bootstrap {
				if u.Protocol == "https" {
					// Resolve before the zakop-doh handler checks its IPv4 target.
					out["targetStrategy"] = "ForceIPv4"
				} else {
					sockopt["domainStrategy"] = "ForceIPv4"
				}
			}
			if via != "" {
				sockopt["dialerProxy"] = via
			}
			if len(sockopt) > 0 {
				stream["sockopt"] = sockopt
			}
			return out
		}
		real = secure("zakop-real", "")
		if proxy != "blocked" {
			_, pool := cfg.OutboundPoolByTag(proxy)
			for _, g := range r.groups {
				pool = pool || g.Tag == proxy
			}
			if pool {
				r.Outbounds = append(r.Outbounds, object{"tag": "zakop-dns-pool", "protocol": "loopback", "settings": object{"inboundTag": "dns-pool-in"}})
				routes["dns-pool-in"] = proxy
				proxy = "zakop-dns-pool"
			}
			r.Outbounds = append(r.Outbounds, secure("zakop-secure-proxy", proxy))
			proxy = "zakop-secure-proxy"
		}
	}
	r.Outbounds = append(r.Outbounds, real)
	tunnel(m.CoreDNSRealDirectAddr(), "dns-real-direct-in", network, "zakop-real")
	tunnel(m.CoreDNSRealProxyAddr(), "dns-real-proxy-in", network, proxy)
	return routes
}
