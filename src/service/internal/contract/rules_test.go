package contract

import (
	"slices"
	"strings"
	"testing"
)

func TestValidTenant(t *testing.T) {
	for _, tc := range []struct {
		name, tenant string
		valid        bool
	}{
		{"allowed charset", "Aa0._@/+-", true},
		{"max length", strings.Repeat("a", 128), true},
		{"too long", strings.Repeat("a", 129), false},
		{"empty", "", false},
		{"colon", "a:b", false},
		{"whitespace", "a b", false},
		{"non-ASCII", "café", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidTenant(tc.tenant); got != tc.valid {
				t.Errorf("ValidTenant(%q) = %v, want %v", tc.tenant, got, tc.valid)
			}
		})
	}
}

func TestFailureHeld(t *testing.T) {
	for _, tc := range []struct {
		name  string
		f     *Failure
		clock uint64
		want  bool
	}{
		{"missing", nil, 0, false},
		{"zero means no hold", &Failure{}, 0, false},
		{"before expiry", &Failure{Hold: 3}, 2, true},
		{"inclusive expiry", &Failure{Hold: 3}, 3, true},
		{"expired", &Failure{Hold: 3}, 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.f.Held(tc.clock); got != tc.want {
				t.Errorf("Held(%d) = %v, want %v", tc.clock, got, tc.want)
			}
		})
	}
}

func TestFoldVote(t *testing.T) {
	first := VoteEntry{N: 1, Tier: TierLow, K: 3}
	last := VoteEntry{N: 3, Tier: TierHigh, K: 3}
	middle := VoteEntry{N: 2, Tier: TierMedium, K: 1}
	for _, tc := range []struct {
		name  string
		add   VoteAdd
		want  []VoteEntry
		added bool
	}{
		{"middle entry applies its cap before the last entry", VoteAdd{N: 2, Add: TierMedium, K: 1}, []VoteEntry{middle, last}, true},
		{"duplicate leaves entries unchanged", VoteAdd{N: 1, Add: TierHigh, K: 1}, []VoteEntry{first, last}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backing := [3]VoteEntry{first, last}
			got, added := FoldVote(backing[:2], tc.add)
			if added != tc.added || !slices.Equal(got, tc.want) {
				t.Errorf("FoldVote = (%+v, %v), want (%+v, %v)", got, added, tc.want, tc.added)
			}
			if backing != ([3]VoteEntry{first, last}) {
				t.Errorf("FoldVote modified input: %+v", backing)
			}
		})
	}
}
