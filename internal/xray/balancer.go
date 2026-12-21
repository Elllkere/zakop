package xray

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	directprobe "github.com/elllkere/zakop/experimental/xray/probe"
	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/importer"
)

type costRule struct {
	Regexp   bool    `json:"regexp"`
	Match    string  `json:"match"`
	Value    float32 `json:"value"`
	compiled *regexp.Regexp
}

// Xray applies the first matching cost to the original tag, optionally
// deriving it from the matched text. Private prefixes must not affect weights.
var numberInTag = regexp.MustCompile(`[0-9]+(?:[.][0-9]+)?`)

func memberCost(rules []costRule, tag string) float32 {
	for _, c := range rules {
		match := c.Match
		if c.Regexp {
			match = c.compiled.FindString(tag)
		} else if !strings.Contains(tag, match) {
			continue
		}
		if match == "" {
			continue
		}
		if c.Value > 0 {
			return c.Value
		}
		v, err := strconv.ParseFloat(numberInTag.FindString(match), 32)
		if err == nil {
			return float32(v)
		}
		break
	}
	return 1
}

// Xray's StringList accepts both arrays and comma-separated selectors.
type selectors []string

func (s *selectors) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var list string
		if err := json.Unmarshal(data, &list); err != nil {
			return err
		}
		*s = strings.Split(list, ",")
		return nil
	}
	return json.Unmarshal(data, (*[]string)(s))
}

type balancerSpec struct {
	Tag      string    `json:"tag"`
	Selector selectors `json:"selector"`
	Fallback string    `json:"fallbackTag,omitempty"`
	Strategy struct {
		Type     string `json:"type"`
		Settings *struct {
			Expected  int32      `json:"expected,omitempty"`
			Tolerance float64    `json:"tolerance,omitempty"`
			MaxRTT    string     `json:"maxRTT,omitempty"`
			Baselines []string   `json:"baselines,omitempty"`
			Costs     []costRule `json:"costs,omitempty"`
		} `json:"settings,omitempty"`
	} `json:"strategy"`
}
type pingConfig struct {
	Destination  string `json:"destination,omitempty"`
	Connectivity string `json:"connectivity,omitempty"`
	Interval     string `json:"interval,omitempty"`
	Timeout      string `json:"timeout,omitempty"`
	Sampling     int    `json:"sampling,omitempty"`
	Method       string `json:"httpMethod,omitempty"`
}
type burstConfig struct {
	Subjects []string    `json:"subjectSelector"`
	Ping     *pingConfig `json:"pingConfig"`
}
type groupProfile struct {
	Balancer  json.RawMessage   `json:"balancer"`
	Burst     *burstConfig      `json:"burstObservatory,omitempty"`
	Outbounds []json.RawMessage `json:"outbounds"`
}

func matchesTag(tag string, selectors []string) bool {
	for _, s := range selectors {
		if strings.HasPrefix(tag, s) {
			return true
		}
	}
	return false
}

func (b balancerSpec) validate(burst *burstConfig) error {
	if b.Tag == "" || len(b.Selector) == 0 {
		return fmt.Errorf("balancer requires a tag and selector")
	}
	switch strings.ToLower(b.Strategy.Type) {
	case "", "random", "roundrobin":
	case "leastload", "leastping":
		if burst == nil {
			return fmt.Errorf("leastLoad / leastPing requires burstObservatory")
		}
	default:
		return fmt.Errorf("unsupported balancer strategy")
	}
	if s := b.Strategy.Settings; s != nil {
		if !strings.EqualFold(b.Strategy.Type, "leastLoad") && compact(s) != "{}" {
			return fmt.Errorf("strategy settings require leastLoad")
		}
		// Pass the original values through. Xray clamps tolerance to [0,1]
		// and negative expected to zero when building leastLoad.
		for _, v := range append(s.Baselines, s.MaxRTT) {
			if v != "" {
				if _, err := time.ParseDuration(v); err != nil {
					return fmt.Errorf("invalid leastLoad duration")
				}
			}
		}
		for i, c := range s.Costs {
			if c.Regexp {
				re, err := regexp.Compile(c.Match)
				if err != nil {
					return fmt.Errorf("invalid leastLoad cost regexp")
				}
				s.Costs[i].compiled = re
			}
		}
	}
	if burst == nil {
		if b.Fallback != "" {
			return fmt.Errorf("fallbackTag requires burstObservatory")
		}
		return nil
	}
	p := burst.Ping
	if p == nil || len(burst.Subjects) == 0 {
		return fmt.Errorf("burstObservatory requires pingConfig and subjectSelector")
	}
	if p.Destination != "" {
		u, err := url.Parse(p.Destination)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return fmt.Errorf("invalid pingConfig.destination")
		}
	}
	if p.Method != "" && p.Method != "GET" && p.Method != "HEAD" {
		return fmt.Errorf("unsupported pingConfig.httpMethod")
	}
	if p.Sampling < 0 || p.Sampling > 100 {
		return fmt.Errorf("invalid pingConfig.sampling")
	}
	for _, v := range []string{p.Interval, p.Timeout} {
		if v != "" {
			if d, err := time.ParseDuration(v); err != nil || d < 0 || d > 24*time.Hour {
				return fmt.Errorf("invalid pingConfig duration")
			}
		}
	}
	return nil
}

// A warning does not disable testing or use of the outbound.
type ProbeWarning struct {
	SharedWith          string `json:"shared_with,omitempty"`
	ConnectivityIgnored bool   `json:"connectivity_ignored,omitempty"`
}

// Xray has one burstObservatory per process. Only successfully built,
// active groups participate, in UCI order. Never change the stored profiles.
func (r *Router) observe(tag string, ping pingConfig, subjects []string) {
	var note ProbeWarning
	if ping.Connectivity != "" && !directprobe.ValidURL(ping.Connectivity) {
		ping.Connectivity = ""
		note.ConnectivityIgnored = true
	}
	if r.Burst == nil {
		r.Burst = &burstConfig{Ping: &ping}
		r.probeOwner = tag
	} else if !samePing(*r.Burst.Ping, ping) {
		note.SharedWith = r.probeOwner
	}
	r.Burst.Subjects = append(r.Burst.Subjects, subjects...)
	if note != (ProbeWarning{}) {
		if r.ProbeWarnings == nil {
			r.ProbeWarnings = map[string]ProbeWarning{}
		}
		r.ProbeWarnings[tag] = note
	}
}

// Compare effective Xray defaults, keeping the owner's original encoding.
func samePing(a, b pingConfig) bool {
	normalize := func(p pingConfig) pingConfig {
		if p.Destination == "" {
			p.Destination = "https://connectivitycheck.gstatic.com/generate_204"
		}
		if p.Method == "" {
			p.Method = "HEAD"
		}
		if p.Sampling == 0 {
			p.Sampling = 10
		}
		interval, _ := time.ParseDuration(p.Interval)
		if interval == 0 {
			interval = time.Minute
		}
		p.Interval = max(10*time.Second, interval).String()
		timeout, _ := time.ParseDuration(p.Timeout)
		if timeout == 0 {
			timeout = 5 * time.Second
		}
		p.Timeout = timeout.String()
		return p
	}
	return normalize(a) == normalize(b)
}

// A group occupies one public policy tag. Resolve prefixes against the source
// tags first. Delimited private prefixes prevent overlap with other groups,
// ordinary outputs, and the fallback if it was outside the selector.
const memberPrefix = "zakop@"

func (r *Router) addGroup(o config.Outbound, tag string) error {
	var g groupProfile
	if err := decodeJSON(o.XrayProfile, &g); err != nil {
		return err
	}
	var b balancerSpec
	if err := decodeJSON(string(g.Balancer), &b); err != nil {
		return err
	}
	if err := b.validate(g.Burst); err != nil {
		return err
	}
	var outputs []object
	var costs []costRule
	var selected, observed, members []string
	var fallback string
	seen := map[string]bool{}
	for i, raw := range g.Outbounds {
		var id struct{ Tag, Protocol string }
		if json.Unmarshal(raw, &id) != nil || id.Tag == "" || seen[id.Tag] {
			return fmt.Errorf("missing or duplicate member tag #%d", i+1)
		}
		seen[id.Tag] = true
		selectedMember := matchesTag(id.Tag, b.Selector)
		if !selectedMember && id.Tag != b.Fallback {
			continue
		}
		// A blackhole fallback means fail closed, never a proxy candidate
		// or a probe target. All generated configurations own "blocked".
		if id.Tag == b.Fallback && strings.EqualFold(id.Protocol, "blackhole") && !selectedMember {
			var block struct {
				Tag, Protocol string
				Settings      struct{ Response struct{ Type string } }
			}
			if err := decodeJSON(string(raw), &block); err != nil {
				return fmt.Errorf("blackhole fallback: %w", err)
			}
			if typ := block.Settings.Response.Type; typ != "" && typ != "none" {
				return fmt.Errorf("unsupported blackhole fallback response")
			}
			fallback = "blocked"
			continue
		}
		name := fmt.Sprintf("%s%d@%d@%s", memberPrefix, len(r.Outbounds), i, id.Tag)
		_, out, err := buildNative(raw, name)
		if err != nil {
			return fmt.Errorf("server #%d: %w", i+1, err)
		}
		outputs = append(outputs, out)
		members = append(members, name)
		if selectedMember {
			selected = append(selected, name)
			if s := b.Strategy.Settings; s != nil && len(s.Costs) != 0 {
				v := memberCost(s.Costs, id.Tag)
				if v != 1 {
					costs = append(costs, costRule{Regexp: true, Match: "^" + regexp.QuoteMeta(name) + "$", Value: v})
				}
			}
		}
		if id.Tag == b.Fallback {
			fallback = name
		}
		if g.Burst != nil && matchesTag(id.Tag, g.Burst.Subjects) {
			observed = append(observed, name)
		}
	}
	if len(selected) == 0 {
		return fmt.Errorf("balancer selector matches no servers")
	}
	if b.Fallback != "" && fallback == "" {
		return fmt.Errorf("fallbackTag does not reference a proxy")
	}
	if g.Burst != nil {
		if len(observed) == 0 {
			return fmt.Errorf("subjectSelector matches no balancer servers")
		}
		r.observe(tag, *g.Burst.Ping, observed)
	}
	if b.Strategy.Settings != nil {
		b.Strategy.Settings.Costs = costs
	}
	rules, _ := r.Routing["balancers"].([]object)
	r.Routing["balancers"] = append(rules, object{"tag": tag, "selector": selected, "fallbackTag": fallback, "strategy": b.Strategy})
	r.Outbounds = append(r.Outbounds, outputs...)
	r.groups = append(r.groups, config.OutboundPool{Tag: tag, Outbounds: members})
	return nil
}

func ValidateProfile(o config.Outbound) error {
	if o.Type == "balancer" {
		r := Router{Routing: object{}}
		return r.addGroup(o, o.Tag)
	}
	_, err := Outbound(importer.StoredProfile(o), o.Tag)
	return err
}
