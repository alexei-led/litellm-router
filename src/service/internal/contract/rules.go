package contract

import (
	"cmp"
	"slices"
	"strings"
)

// WireVersion is the value of the x-router-contract request header.
const WireVersion = "2"

// ValidTenant reports whether a tenant is valid for routing and catalog lookup.
func ValidTenant(tenant string) bool {
	if len(tenant) < 1 || len(tenant) > 128 {
		return false
	}
	for _, c := range tenant {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._@/+-", c)) {
			return false
		}
	}
	return true
}

// Held reports whether a failure hold is active at clock, including its last turn.
func (v *Failure) Held(clock uint64) bool {
	return v != nil && v.Hold > 0 && clock <= v.Hold
}

// FoldVote inserts add in sequence order without modifying the input slice.
// Votes must be ordered by N. A duplicate N leaves votes unchanged and returns false.
func FoldVote(votes []VoteEntry, add VoteAdd) ([]VoteEntry, bool) {
	i, found := slices.BinarySearchFunc(votes, add.N, func(e VoteEntry, n uint64) int {
		return cmp.Compare(e.N, n)
	})
	if found {
		return votes, false
	}
	entries := make([]VoteEntry, 0, len(votes)+1)
	entries = append(entries, votes[:i]...)
	entries = append(entries, VoteEntry{Tier: add.Add, N: add.N, K: add.K})
	entries = append(entries, votes[i:]...)
	// Apply each entry's cap in sequence. Previously dropped entries cannot
	// be recovered by a subsequent, larger cap (AD-24).
	start := 0
	for i, v := range entries {
		if uint64(i+1-start) > v.K {
			start = i + 1 - int(v.K) // #nosec G115 -- The comparison bounds K below the int-sized window length.
		}
	}
	return entries[start:], true
}

// MatchesSnapshot reports whether the review cursor matches count. A rating
// without a cursor is not tied to a specific snapshot.
func (v *Rate) MatchesSnapshot(count uint64) bool {
	return v == nil || v.Obs == nil || *v.Obs == count
}
