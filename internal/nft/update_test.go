package nft

import (
	"net"
	"strings"
	"testing"

	"github.com/elllkere/zakop/internal/config"
	"github.com/elllkere/zakop/internal/policy"
)

func TestRuleSetChanges(t *testing.T) {
	cfg := testConfig()
	cfg.Rules = []config.Rule{providerRule("one", 100, "proxy"), providerRule("two", 200, "direct"), providerRule("three", 300, "proxy")}
	cfg.Rules[0].DomainProviders = []string{"domains"}
	build := func(first, second string) string {
		in := Input{Config: cfg, RuleCIDRs: map[int][]*net.IPNet{2: policy.MustIPv4CIDRs("1.2.3.4/32")}}
		for i, s := range []string{first, second} {
			if s != "" {
				in.RuleCIDRs[i] = policy.MustIPv4CIDRs(s)
			}
		}
		table, err := Generate(in)
		if err != nil {
			t.Fatal(err)
		}
		return table
	}
	before, after := build("", "1.1.1.0/24"), build("8.8.8.0/24", "")
	if !strings.Contains(before, "ip daddr 198.18.0.0/15 meta l4proto") {
		t.Fatal("missing FakeIP path for first provider download")
	}
	apply, undo, err := RuleSetChanges(before, after)
	if err != nil {
		t.Fatal(err)
	}
	if apply != "flush set inet zakop rule4_0000\nadd element inet zakop rule4_0000 { 8.8.8.0/24 }\nflush set inet zakop rule4_0001\n" {
		t.Fatal(apply)
	}
	reverse, _, err := RuleSetChanges(after, before)
	if err != nil || undo != reverse {
		t.Fatalf("bad rollback: %s %v", undo, err)
	}
	if _, _, err := RuleSetChanges(before, strings.Replace(after, "ct status dnat", "ct status snat", 1)); err == nil {
		t.Fatal("accepted a changed chain")
	}
}
