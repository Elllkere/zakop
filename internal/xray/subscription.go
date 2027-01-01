package xray

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
)

// Keep recoverable entries editable. Strict ParseNode remains available to
// previews and callers that require a working proxy.
func editableLink(raw string) (importer.Node, error) {
	p, err := importer.ParseProfile(raw)
	if err != nil {
		u, e := url.Parse(raw)
		if e != nil || u.Hostname() == "" {
			return importer.Node{}, err
		}
		switch strings.ToLower(u.Scheme) {
		case "vless", "trojan", "ss", "hysteria2", "hy2", "vmess", "tuic", "wireguard", "wg", "socks", "socks5", "ssr":
		default:
			return importer.Node{}, err
		}
		// Keep the endpoint and credentials when the query cannot be represented.
		// Never save the original link or activate a stripped-down profile.
		u.RawQuery = ""
		p, e = importer.ParseProfile(u.String())
		if e != nil {
			// Opaque links (e.g. VMess) can encode secrets in the host.
			// Keep a repairable entry without exposing the payload on its card.
			p.Outbound = config.Outbound{Enabled: true, Type: "unsupported", Label: u.Fragment}
			if p.Outbound.Label == "" {
				p.Outbound.Label = strings.ToUpper(u.Scheme)
			}
			if port, err := strconv.Atoi(u.Port()); err == nil {
				p.Outbound.Server, p.Outbound.Port = u.Hostname(), port
			}
		}
		p.Outbound.ImportError = err.Error()
	} else {
		normalized := p
		if _, e := buildOutbound(&normalized, "check"); e == nil {
			p = normalized
		}
	}
	return profileNode(p, raw), nil
}

func joinIgnored(existing, extra string) string {
	if existing == "" {
		return extra
	}
	if extra == "" || strings.Contains(", "+existing+", ", ", "+extra+", ") {
		return existing
	}
	return existing + ", " + extra
}

func ParseSubscription(data string) ([]importer.Node, string, error) {
	text := strings.TrimSpace(importer.SubscriptionText(data))
	if !strings.HasPrefix(text, "[") && !strings.HasPrefix(text, "{") {
		return importer.ParseWith(text, editableLink)
	}
	return parseProfiles(text, false)
}

// ParseHapp reads a supplementary response. A separator or a broken
// unrelated profile must not discard valid groups from the same feed.
func ParseHapp(data string) ([]importer.Node, string, error) {
	text := strings.TrimSpace(importer.SubscriptionText(data))
	if !strings.HasPrefix(text, "[") && !strings.HasPrefix(text, "{") {
		return nil, "", fmt.Errorf("expected Xray JSON, received a non-JSON response")
	}
	return parseProfiles(text, true)
}

func parseProfiles(text string, supplemental bool) ([]importer.Node, string, error) {
	var docs []map[string]json.RawMessage
	if strings.HasPrefix(text, "{") {
		text = "[" + text + "]"
	}
	if json.Unmarshal([]byte(text), &docs) != nil {
		return nil, "", fmt.Errorf("invalid Xray subscription JSON")
	}
	var nodes []importer.Node
	var groupBytes, skipped int
	for i, doc := range docs {
		var label string
		json.Unmarshal(doc["remarks"], &label)
		if label == "" {
			json.Unmarshal(doc["name"], &label)
		}
		label = strings.TrimSpace(label)
		var outs []json.RawMessage
		if doc["protocol"] != nil {
			delete(doc, "remarks")
			delete(doc, "name")
			outs = []json.RawMessage{json.RawMessage(compact(doc))}
		} else if json.Unmarshal(doc["outbounds"], &outs) != nil || len(outs) == 0 {
			if supplemental {
				skipped++
				continue
			}
			return nil, "", fmt.Errorf("profile #%d: missing Xray outbounds", i+1)
		}
		var routing struct{ Balancers []json.RawMessage }
		if raw := doc["routing"]; raw != nil && json.Unmarshal(raw, &routing) != nil {
			if supplemental {
				skipped++
				continue
			}
			return nil, "", fmt.Errorf("profile #%d: invalid routing.balancers", i+1)
		}
		var ignored []string
		if doc["protocol"] == nil {
			for key := range doc {
				switch key {
				case "log", "dns", "inbounds", "routing", "remarks", "name", "outbounds", "burstObservatory", "policy", "stats":
				default:
					if !fieldName.MatchString(key) {
						key = "unknown"
					}
					ignored = append(ignored, key)
				}
			}
			var fields map[string]json.RawMessage
			json.Unmarshal(doc["routing"], &fields)
			for key := range fields {
				switch key {
				case "rules", "balancers", "domainStrategy", "domainMatcher":
				default:
					if !fieldName.MatchString(key) {
						key = "unknown"
					}
					ignored = append(ignored, "routing."+key)
				}
			}
			sort.Strings(ignored)
		}
		add := func(o config.Outbound, raw, skipped string) {
			if o.Label == "" {
				o.Label = o.Server
			}
			nodes = append(nodes, importer.Node{Outbound: o, Raw: raw, Ignored: joinIgnored(strings.Join(ignored, ", "), skipped)})
		}
		for _, raw := range routing.Balancers {
			var b balancerSpec
			// Keep unknown options in the editor. Strict decoding at validation time
			// prevents Xray from silently ignoring them.
			json.Unmarshal(raw, &b)
			name := label
			if name == "" {
				name = b.Tag
			} else if len(routing.Balancers) > 1 {
				name += " / " + b.Tag
			}
			group := object{"balancer": raw}
			if burst := doc["burstObservatory"]; burst != nil {
				group["burstObservatory"] = burst
			}
			var members []json.RawMessage
			var skipped string
			for _, out := range outs {
				var id struct{ Tag string }
				json.Unmarshal(out, &id)
				if matchesTag(id.Tag, b.Selector) || (b.Fallback != "" && b.Fallback == id.Tag) {
					groupBytes += len(out)
					if groupBytes > 16<<20 {
						return nil, "", fmt.Errorf("expanded balancer profiles exceed 16 MiB")
					}
					members = append(members, out)
					if strings.Contains(string(out), "scMaxConcurrentPosts") {
						if p, _, err := buildNative(out, "check"); err == nil {
							skipped = joinIgnored(skipped, p.Ignored)
						}
					}
				}
			}
			group["outbounds"] = members
			o := config.Outbound{Enabled: true, Label: name, Type: "balancer", XrayProfile: compact(group)}
			add(o, "balancer:"+name, skipped)
		}
		if len(routing.Balancers) > 0 {
			continue
		}
		for _, raw := range outs {
			var id struct{ Tag, Protocol string }
			if json.Unmarshal(raw, &id) != nil || id.Protocol == "" {
				if supplemental {
					skipped++
					continue
				}
				return nil, "", fmt.Errorf("profile #%d: invalid outbound", i+1)
			}
			switch strings.ToLower(id.Protocol) {
			case "blackhole", "freedom", "dns", "loopback":
				continue
			}
			p, _, err := buildNative(raw, "check")
			o := p.Outbound
			if err != nil {
				// Preserve the numeric marker even in a JSON-only profile so
				// matching cannot substitute an unrelated singleton balancer.
				marker := ""
				if importer.NumericServer(o.Server) {
					marker = o.Server
				}
				o = config.Outbound{Enabled: true, Label: id.Tag, Type: "xray", Server: marker, XrayProfile: compact(raw)}
			}
			if label != "" {
				o.Label = label
			}
			add(o, string(raw), p.Ignored)
		}
	}
	if len(nodes) == 0 {
		return nil, "", fmt.Errorf("no Xray proxy profiles found")
	}
	if skipped > 0 {
		return nodes, fmt.Sprintf("skipped %d malformed entries", skipped), nil
	}
	return nodes, "", nil
}

func ImportReport(nodes []importer.Node, warning string) string {
	var problems []string
	if warning != "" {
		problems = append(problems, warning)
	}
	for i, n := range nodes {
		if len(problems) >= 8 {
			break
		}
		if err := ValidateProfile(n.Outbound); err != nil {
			problems = append(problems, fmt.Sprintf("#%d unsupported: %s", i+1, err))
		} else if n.Ignored != "" && warning == "" {
			problems = append(problems, fmt.Sprintf("#%d ignored %s", i+1, n.Ignored))
		}
	}
	return strings.Join(problems, "; ")
}
