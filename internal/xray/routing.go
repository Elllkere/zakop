package xray

import (
	"bytes"
	_ "embed"
	"fmt"
	"sort"
	"strings"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/proxyroute"
	"github.com/elllkere/zakop/internal/ruleengine"
)

//go:embed routing.lua
var routeLogic []byte

// Emit data only. Go/JSON \u escapes do not have the same meaning in Lua 5.1.
func literal(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 32 || c == 127:
			fmt.Fprintf(b, "\\%03d", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
}

func writeMap(b *bytes.Buffer, name string, data map[string]string) {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b.WriteString("local " + name + " = {\n")
	for _, k := range keys {
		b.WriteByte('[')
		literal(b, k)
		b.WriteString("]=")
		literal(b, data[k])
		b.WriteString(",\n")
	}
	b.WriteString("}\n")
}

func matchers(b *bytes.Buffer, equal, contains, prefix, suffix []string) {
	b.WriteByte('{')
	for i, values := range [][]string{equal, contains, prefix, suffix} {
		b.WriteByte('{')
		for _, v := range values {
			v = strings.TrimRight(strings.ToLower(strings.TrimSpace(v)), ".")
			if v == "" {
				continue
			}
			if i == 0 {
				b.WriteByte('[')
			}
			literal(b, v)
			if i == 0 {
				b.WriteString("]=true")
			}
			b.WriteByte(',')
		}
		b.WriteString("},")
	}
	b.WriteByte('}')
}

func routingScript(cfg config.Config, targets []proxyroute.Target, rules []config.Rule, dnsRoutes map[string]string) []byte {
	var b bytes.Buffer
	writeMap(&b, "dns", dnsRoutes)
	b.WriteString("local pools = {\n")
	for _, p := range cfg.OutboundPools {
		b.WriteByte('[')
		literal(&b, p.Tag)
		b.WriteString("]={")
		for _, member := range p.Outbounds {
			b.WriteByte('[')
			literal(&b, member)
			b.WriteString("]=true,")
		}
		b.WriteString("},\n")
	}
	b.WriteString("}\n")
	ports := map[string]string{}
	for _, t := range targets {
		tag := t.Tag
		if tag == "" {
			tag = "blocked"
		} // client FakeIP listener has no packet fallback
		ports[t.Inbound] = tag
	}
	writeMap(&b, "ports", ports)
	clients := map[string]string{}
	for _, c := range cfg.Clients {
		if c.Policy == "direct" {
			clients[c.IP] = "blocked"
		}
		if c.Policy == "proxy" {
			clients[c.IP] = c.Outbound
		}
	}
	writeMap(&b, "clients", clients)
	b.WriteString("local fake = ")
	if cfg.Main.FakeIPEnabled {
		b.WriteString("require(\"xray.geodata\").BuildIPMatcher(")
		literal(&b, cfg.Main.FakeIPRange)
		b.WriteString(")\n")
	} else {
		b.WriteString("nil\n")
	}
	b.WriteString("local rules = {\n")
	for _, rule := range rules {
		if !cfg.Main.FakeIPEnabled || cfg.Main.RoutingMode == "global" || !rule.Enabled || !ruleengine.HasDomainIncludes(rule) {
			continue
		}
		tag := "blocked"
		if rule.Action == "proxy" && rule.DNSMode != "real_ip" {
			tag = rule.Outbound
		}
		b.WriteString("{src=")
		literal(&b, rule.ClientIP)
		b.WriteString(",tag=")
		literal(&b, tag)
		b.WriteString(",include=")
		matchers(&b, rule.DomainEquals, rule.DomainContains, rule.DomainStartsWith, rule.DomainEndsWith)
		b.WriteString(",exclude=")
		matchers(&b, rule.ExcludeDomainEquals, rule.ExcludeDomainContains, rule.ExcludeDomainStartsWith, rule.ExcludeDomainEndsWith)
		b.WriteString("},\n")
	}
	b.WriteString("}\n")
	b.Write(routeLogic)
	return b.Bytes()
}
