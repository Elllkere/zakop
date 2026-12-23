package nft

import (
	"fmt"
	"strings"
)

// RuleSetChanges compares two snapshots produced by Generate. Only the
// elements of rule4 sets may vary. Every other line, including chain order,
// marks, ports and bypass rules, must still match the active snapshot.
func RuleSetChanges(old, next string) (apply, undo string, err error) {
	var forward, reverse strings.Builder
	var set string
	for old != "" || next != "" {
		a, restA, _ := strings.Cut(old, "\n")
		b, restB, _ := strings.Cut(next, "\n")
		if set != "" {
			const prefix = "\t\telements = "
			before, hasA := strings.CutPrefix(a, prefix)
			after, hasB := strings.CutPrefix(b, prefix)
			if hasA || hasB {
				if a != b {
					writeReplacement(&forward, set, after, hasB)
					writeReplacement(&reverse, set, before, hasA)
				}
				if hasA {
					old = restA
				}
				if hasB {
					next = restB
				}
				set = ""
				continue
			}
		}
		if a != b {
			return "", "", fmt.Errorf("nft policy changed outside provider sets, reload required")
		}
		if strings.HasPrefix(a, "\tset rule4_") {
			set = strings.TrimSuffix(strings.TrimPrefix(a, "\tset "), " {")
		} else if a == "\t}" {
			set = ""
		}
		old, next = restA, restB
	}
	return forward.String(), reverse.String(), nil
}

func writeReplacement(b *strings.Builder, set, elements string, present bool) {
	fmt.Fprintf(b, "flush set inet zakop %s\n", set)
	if present {
		fmt.Fprintf(b, "add element inet zakop %s %s\n", set, elements)
	}
}
