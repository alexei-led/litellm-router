package state_test

import (
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func TestScopeVectors(t *testing.T) {
	t.Parallel()
	vectors, err := fixture.LoadAs[[]fixture.ScopeVector](t.Context(), "vectors/scope.json")
	if err != nil {
		t.Fatal(err)
	}
	text := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			i := v.Input
			hash, ok := state.ScopeHash(i.Tenant, i.Group, i.Principal, text(i.Session), text(i.Child))
			if v.Expect == nil {
				if ok || hash != [32]byte{} {
					t.Fatal("missing session returned a scope")
				}
			} else if !ok || hex.EncodeToString(hash[:]) != *v.Expect || state.ScopeKey(hash) != "rr:s:{"+*v.Expect+"}" {
				t.Fatalf("scope hash %x, key %q", hash, state.ScopeKey(hash))
			}
		})
	}
	if state.ModelHoldKey("tenant", "model") != "rr:h:tenant:m:model" || state.AccountHoldKey("tenant", "acct") != "rr:h:tenant:a:acct" {
		t.Fatal("wrong hold key prefix")
	}
}

func TestRouteFixturesDecodeAsRecords(t *testing.T) {
	t.Parallel()
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "fixtures", "route", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("route fixtures: %v", err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			f := load[fixture.RouteCase](t, "route/"+filepath.Base(path))
			for name, s := range map[string]*contract.ScopeSnapshot{"state": f.Given.State, "commit_conflict": f.Given.CommitConflict, "state_after": f.Expect.StateAfter} {
				if s == nil {
					continue
				}
				data := jsonBytes(t, s)
				r, err := contract.Decode[state.Record](data)
				if err != nil || !reflect.DeepEqual(*s, r) {
					t.Fatalf("%s does not round-trip: %v", name, err)
				}
			}
		})
	}
}

func TestConflictReusesResolvedTiers(t *testing.T) {
	t.Parallel()
	f := load[fixture.RouteCase](t, "route/conflict.json")
	if f.Given.CommitConflict == nil || f.Given.NowMS == nil || f.Expect.StateAfter == nil {
		t.Fatal("missing conflict evidence")
	}
	in := input()
	in.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	in.Lineage = *f.Given.CommitConflict.Lin
	in.ConflictRetry = true
	in.PendingTTL = 10 * time.Minute
	winner := *f.Given.State
	if err := json.Unmarshal(jsonBytes(t, f.Given.CommitConflict), &winner); err != nil {
		t.Fatal(err)
	}
	next, res := state.Begin(&winner, in, time.UnixMilli(*f.Given.NowMS))
	want := f.Expect.StateAfter
	if res.Reason != contract.ReasonConflictReused || res.AcquiredLease || !reflect.DeepEqual(next.Pend, want.Pend) || !reflect.DeepEqual(next.Pin, want.Pin) || !reflect.DeepEqual(next.Vote, want.Vote) || *next.N != *want.N {
		t.Fatalf("conflict result %s does not match fixture %s", jsonBytes(t, next), jsonBytes(t, want))
	}
}

func TestBeginLineageResetCasesAndAutoRoundTrip(t *testing.T) {
	t.Parallel()
	auto := load[state.Record](t, "auto-snapshot.json")
	fixture := load[fixture.RouteCase](t, "route/lineage-reset.json")
	original := *fixture.Given.State
	original.Auto, original.Pend = auto.Auto, auto.Pend
	now := time.UnixMilli(1700000000000)
	before := string(jsonBytes(t, original))
	for _, tc := range []struct {
		name   string
		count  uint64
		prefix func(int) (string, bool)
		want   contract.Reason
	}{
		{"forward", 6, func(n int) (string, bool) { return original.Lin.H, uint64(n) == original.Lin.C }, contract.ReasonPinned}, // #nosec G115 -- matchesPrefix passes only stored unsigned counts that fit in int.
		{"edit-at-same-count", original.Lin.C, nil, contract.ReasonLineageReset},
		{"wrong-prefix", 6, func(int) (string, bool) { return "different", true }, contract.ReasonLineageReset},
		{"missing-prefix", 6, nil, contract.ReasonLineageReset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := input()
			in.NewAsk, in.Engine = false, contract.RolloutAuto
			in.Lineage.C, in.PrefixHash = tc.count, tc.prefix
			in.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
			next, res := state.Begin(&original, in, now)
			if tc.want != res.Reason {
				t.Fatalf("reason %s, want %s", res.Reason, tc.want)
			}
			if got := string(jsonBytes(t, original)); got != before {
				t.Fatal("begin mutated input")
			}
			if tc.want == contract.ReasonPinned {
				want := *auto.Auto
				want.Horizon = nil // A distinct begin with the option disabled clears only horizon history.
				if string(jsonBytes(t, next.Auto)) != string(jsonBytes(t, want)) || !reflect.DeepEqual(next.Pend[attempt].A, auto.Pend[attempt].A) {
					t.Fatal("Auto payload changed")
				}
			} else {
				if next.Vote.Dwell != original.Vote.Dwell {
					t.Fatalf("reset dwell = %d, want %d", next.Vote.Dwell, original.Vote.Dwell)
				}
				if next.Pin != nil || next.Goal != nil || len(next.Prov) != 0 || len(next.Pend) != 0 || bool(next.Rate.Due) || next.Fail.Seen != nil || next.Fail.Esc != nil || next.Fail.Idx != nil || next.Fail.Hold != 0 || string(jsonBytes(t, next.Auto)) != `{"act":"code"}` {
					t.Fatalf("reset retained prior lineage: %s", jsonBytes(t, next))
				}
			}
		})
	}
}

func TestInvalidLateRatingDoesNotPreemptReview(t *testing.T) {
	t.Parallel()
	f := load[fixture.RouteCase](t, "route/late-rating.json")
	r := *f.Given.State
	r.Rate = new(*r.Rate)
	r.Rate.P.Low = 0
	in := input()
	in.NewAsk, in.Continuation, in.ReviewEveryRequests = false, true, 1
	in.Lineage.C = 3
	in.PrefixHash = func(int) (string, bool) { return r.Lin.H, true }
	_, b := state.Begin(&r, in, time.UnixMilli(1700000000000))
	if b.Reason != contract.ReasonReview || !b.AcquiredLease {
		t.Fatalf("invalid advice took priority: %+v", b)
	}
}

func TestUnknownModelOrUsageDoesNotMeasure(t *testing.T) {
	t.Parallel()
	now := time.UnixMilli(1700000000000)
	in := input()
	in.NewAsk = false
	r, _ := state.Begin(nil, in, now)
	for _, tc := range []struct {
		name   string
		served *state.ServedRoute
		usage  *contract.Usage
	}{
		{"no served route", nil, &contract.Usage{Input: 1}},
		{"unknown model", &state.ServedRoute{Model: "other"}, &contract.Usage{Input: 1}},
		{"no usage", &state.ServedRoute{Model: "other", Known: true}, nil},
		{"negative output", &state.ServedRoute{Model: "other", Known: true}, &contract.Usage{Input: 1, Output: -1}},
		{"output only", &state.ServedRoute{Model: "other", Known: true}, &contract.Usage{Output: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after, res := state.Settle(r, state.SettleInput{AttemptID: attempt, Kind: contract.OutcomeSuccess, Served: tc.served, Usage: tc.usage}, now)
			if !res.Applied || after.Vote.M != 0 || len(after.Cache) != 0 || after.Pin != nil && after.Pin.Tier != nil {
				t.Fatalf("unexpected measured state %+v", after)
			}
		})
	}
}

func load[T any](t *testing.T, path string) T {
	t.Helper()
	v, err := fixture.LoadAs[T](t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func jsonBytes(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
