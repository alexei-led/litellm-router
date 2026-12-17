package contract

import "testing"

func TestRateMatchesSnapshot(t *testing.T) {
	observed := uint64(7)
	for _, tc := range []struct {
		name  string
		rate  *Rate
		count uint64
		want  bool
	}{
		{"absent rating", nil, 7, true},
		{"absent cursor", &Rate{}, 7, true},
		{"matching cursor", &Rate{Obs: &observed}, 7, true},
		{"different cursor", &Rate{Obs: &observed}, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rate.MatchesSnapshot(tc.count); got != tc.want {
				t.Fatalf("MatchesSnapshot(%d) = %t, want %t", tc.count, got, tc.want)
			}
		})
	}
}
