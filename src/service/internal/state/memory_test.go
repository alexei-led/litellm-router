package state_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	"github.com/alexei-led/litellm-model-router/service/internal/state/statetest"
)

func TestMemoryConformance(t *testing.T) {
	statetest.Run(t, func(_ *testing.T, now func() time.Time) state.Store { return state.NewMemory(now) })
}

const attempt = "018bcfe5-6800-7000-8000-000000000001"

func input() state.BeginInput {
	return state.BeginInput{
		AttemptID: attempt, Lineage: contract.Lineage{C: 1, H: fmt.Sprintf("%064x", 1)}, NewAsk: true,
		LeaseTTL: time.Second, PendingTTL: 10 * time.Second, ScopeTTL: time.Minute,
		AliasDefault: contract.Pending{M: "alias", E: "low", D: "mock", Tier: new(contract.TierLow)},
	}
}

func begin(t *testing.T, m *state.Memory, in state.BeginInput) state.BeginResult {
	t.Helper()
	res, err := m.Begin(t.Context(), [32]byte{1}, in)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func read(t *testing.T, m *state.Memory) state.Record {
	t.Helper()
	r, ok, err := m.Read(t.Context(), [32]byte{1})
	if !ok || err != nil {
		t.Fatalf("read: found=%t, err=%v", ok, err)
	}
	return r
}

// Sliding expiry: a decision write refreshes TTL; a read, stale rate and
// expired outcome don't. Lease and pending expiry are exclusive at exp.
func TestExpiry(t *testing.T) {
	now := time.Unix(1700000000, 0)
	m := state.NewMemory(func() time.Time { return now })
	key := [32]byte{1}
	in := input()
	b := begin(t, m, in)
	now = now.Add(200 * time.Millisecond)
	_, err := m.Commit(t.Context(), key, state.CommitInput{AttemptID: in.AttemptID, Ver: b.Ver, Point: b.Reason, KeepLease: true, Pending: in.AliasDefault, PendingTTL: in.PendingTTL, ScopeTTL: in.ScopeTTL})
	if err != nil {
		t.Fatal(err)
	}
	written := read(t, m)
	now = now.Add(800 * time.Millisecond)
	rated, err := m.Rate(t.Context(), key, state.RateInput{AttemptID: in.AttemptID, Rating: &contract.Rate{}, ScopeTTL: time.Hour})
	if err != nil || !rated.Stale {
		t.Fatalf("past-exp callback: %+v %v", rated, err)
	}
	now = now.Add(9200 * time.Millisecond)
	settled, err := m.Settle(t.Context(), key, state.SettleInput{AttemptID: in.AttemptID, Kind: contract.OutcomeSuccess, ScopeTTL: time.Hour})
	if err != nil || settled.Applied {
		t.Fatalf("past-exp outcome: %+v %v", settled, err)
	}
	now = time.Unix(1700000060, 0)
	if r := read(t, m); *r.Ver != *written.Ver || r.Pin != nil {
		t.Fatalf("no-op changed record: %+v", r)
	}
	now = now.Add(200 * time.Millisecond)
	if _, ok, err := m.Read(t.Context(), key); ok || err != nil {
		t.Fatalf("scope did not expire: %t, %v", ok, err)
	}
	if got := begin(t, m, in); got.Seq != 1 {
		t.Fatalf("scope was not fresh after expiry: %+v", got)
	}
}

func TestRemovedPrimaryStillCountsAsMeasuredHistory(t *testing.T) {
	now := time.Unix(1700000000, 0)
	in := input()
	rec, b := state.Begin(nil, in, now)
	p := in.AliasDefault
	p.P, p.Own = "mock", new(true)
	rec, committed := state.Commit(rec, state.CommitInput{AttemptID: in.AttemptID, Ver: b.Ver, Point: b.Reason,
		Pending: p, PendingTTL: in.PendingTTL, ScopeTTL: in.ScopeTTL}, now)
	if committed.Conflict {
		t.Fatal("failed to stage the primary")
	}
	for _, group := range []string{p.M, "untracked"} {
		t.Run(group, func(t *testing.T) {
			// No event-time catalog match: only the literal group is known.
			got, result := state.Settle(rec, state.SettleInput{AttemptID: in.AttemptID, Kind: contract.OutcomeSuccess,
				Served: &state.ServedRoute{Model: group}, Usage: &contract.Usage{Input: 20, Output: 4}}, now)
			wantMeasured := group == p.M
			if !result.Applied || (got.Vote.M == 1) != wantMeasured || len(got.Cache) != 0 {
				t.Fatalf("settled=%t vote=%+v cache=%v; want measured=%t and no cache observation", result.Applied, got.Vote, got.Cache, wantMeasured)
			}
			if wantMeasured && (got.Pin == nil || got.Pin.M != p.M || got.Pin.P != p.P || got.Pin.D != p.D || got.Pin.Own == nil || !*got.Pin.Own) {
				t.Fatalf("removed primary lost its staged identity: %+v", got.Pin)
			}
		})
	}
}

func TestHoldsExpireIndependently(t *testing.T) {
	now := time.Unix(1700000000, 0)
	m := state.NewMemory(func() time.Time { return now })
	model, account := state.ModelHoldKey("tenant", "m"), state.AccountHoldKey("tenant", "a")
	for k, ttl := range map[string]time.Duration{model: time.Minute, account: time.Hour} {
		if err := m.SetHold(t.Context(), k, ttl); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(time.Minute)
	got, err := m.Holds(t.Context(), []string{model, account})
	if err != nil || len(got) != 1 || got[account] != 59*time.Minute {
		t.Fatalf("remaining holds: %v %v", got, err)
	}
}

func TestCanceledStoreOperationDoesNotWrite(t *testing.T) {
	m := state.NewMemory(func() time.Time { return time.Unix(1700000000, 0) })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	key := [32]byte{1}
	_, err := m.Begin(ctx, key, input())
	if !errors.Is(err, state.ErrUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled begin: %v", err)
	}
	if _, ok, err := m.Read(t.Context(), key); ok || err != nil {
		t.Fatalf("canceled begin wrote record: %t %v", ok, err)
	}
	if err := m.SetHold(ctx, "hold", time.Minute); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("canceled hold: %v", err)
	}
	if _, err := m.Holds(ctx, nil); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("canceled holds: %v", err)
	}
	if _, _, err := m.Read(ctx, key); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("canceled read: %v", err)
	}
}

func TestMemoryDetachesSnapshots(t *testing.T) {
	m := state.NewMemory(func() time.Time { return time.Unix(1700000000, 0) })
	in := input()
	in.NewAsk = false
	in.AliasDefault.P, in.AliasDefault.Own = "mock", new(false)
	in.AliasDefault.FB = &contract.PendingFallback{M: "fallback", P: "mock", Own: new(true)}
	got := begin(t, m, in)
	if got.Pending == nil || got.Record.Run == nil {
		t.Fatalf("begin did not stage the route: %+v", got)
	}
	*in.AliasDefault.Own = true
	*in.AliasDefault.FB.Own = false
	*got.Pending.Own = true
	*got.Record.Run.Own = false
	*in.AliasDefault.Tier = contract.TierHigh
	*got.Pending.Tier = contract.TierMicro
	*got.Record.Ver = 100
	got.Record.Lin.C = 20
	delete(got.Record.Pend, in.AttemptID)
	first := read(t, m)
	if first.Lin.C != 1 || *first.Ver != 1 || *first.Pend[in.AttemptID].Tier != contract.TierLow {
		t.Fatalf("begin result aliased stored state: %+v", first)
	}
	p := first.Pend[in.AttemptID]
	if *p.Own || !*p.FB.Own || !*first.Run.Own {
		t.Fatalf("begin aliased stored ownership: pending=%+v run=%+v", p, first.Run)
	}
	*p.Tier = contract.TierHigh
	*p.Own, *p.FB.Own, *first.Run.Own = true, false, false
	fresh := read(t, m)
	p = fresh.Pend[in.AttemptID]
	if *p.Tier != contract.TierLow || *p.Own || !*p.FB.Own || !*fresh.Run.Own {
		t.Fatal("read aliased the stored record")
	}
}

func TestParallelBeginsSerialize(t *testing.T) {
	m := state.NewMemory(func() time.Time { return time.Unix(1700000000, 0) })
	const n = 32
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			in := input()
			in.AttemptID = fmt.Sprintf("018bcfe5-6800-7000-8000-%012d", i)
			if _, err := m.Begin(t.Context(), [32]byte{1}, in); err != nil {
				t.Errorf("begin: %v", err)
			}
		})
	}
	wg.Wait()
	r := read(t, m)
	if *r.N != n || *r.Ver != n || len(r.Pend) != 4 {
		t.Fatalf("parallel writes lost counters or limit: %+v", r)
	}
}

func BenchmarkBegin(b *testing.B) {
	m := state.NewMemory(func() time.Time { return time.Unix(1700000000, 0) })
	in := input()
	in.NewAsk, in.Continuation = false, true
	in.PrefixHash = func(int) (string, bool) { return in.Lineage.H, true }
	ids := [5]string{attempt, "018bcfe5-6800-7000-8000-000000000002", "018bcfe5-6800-7000-8000-000000000003", "018bcfe5-6800-7000-8000-000000000004", "018bcfe5-6800-7000-8000-000000000005"}
	idx := 0
	b.ReportAllocs()
	for b.Loop() {
		in.Lineage.C++
		in.AttemptID = ids[idx%len(ids)]
		idx++
		if _, err := m.Begin(b.Context(), [32]byte{1}, in); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMemoryClaimDoesNotRenew(t *testing.T) {
	now := time.Unix(1, 0)
	mem := state.NewMemory(func() time.Time { return now })
	key := state.EventKey("o", "synthetic-tenant", "synthetic-attempt")
	for _, step := range []struct {
		advance time.Duration
		first   bool
	}{{0, true}, {time.Second, false}, {time.Second, true}} {
		now = now.Add(step.advance)
		first, err := mem.Claim(t.Context(), key, 2*time.Second)
		if err != nil || first != step.first {
			t.Fatalf("claim = %t, %v; want %t", first, err, step.first)
		}
	}
}

func TestConflictRetryPreservesNewerLineage(t *testing.T) {
	m := state.NewMemory(time.Now)
	key := [32]byte{1}
	a := input()
	a.NewAsk, a.Continuation = false, true
	started := begin(t, m, a)
	if started.Pending == nil {
		t.Fatal("A did not stage its first route")
	}
	b := input()
	b.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	b.AliasDefault.M = "winner"
	b.NewAsk = false
	b.Continuation = true
	b.Lineage = contract.Lineage{C: 2, H: fmt.Sprintf("%064x", 2)}
	b.PrefixHash = func(int) (string, bool) { return a.Lineage.H, true }
	winner := begin(t, m, b)
	if winner.Pending == nil {
		t.Fatalf("winner pending missing: %+v", winner)
	}
	result, err := m.Commit(t.Context(), key, state.CommitInput{AttemptID: a.AttemptID, Ver: started.Ver, Restage: true, Pending: a.AliasDefault, ScopeTTL: a.ScopeTTL, PendingTTL: a.PendingTTL})
	if err != nil || !result.Conflict {
		t.Fatalf("lost commit: %+v %v", result, err)
	}
	a.ConflictRetry = true
	reused := begin(t, m, a)
	if reused.Reason != contract.ReasonConflictReused || reused.Record.Lin == nil || *reused.Record.Lin != b.Lineage || reused.Pending == nil || reused.Pending.M != a.AliasDefault.M {
		t.Errorf("retry lost winning lineage: %+v", reused)
	}
	stale, err := m.Settle(t.Context(), key, state.SettleInput{AttemptID: a.AttemptID, Kind: contract.OutcomeSuccess, Served: &state.ServedRoute{Model: "stale", Domain: "mock", Known: true}, ScopeTTL: a.ScopeTTL})
	if err != nil || stale.Applied {
		t.Errorf("stale attempt was not fenced: %+v %v", stale, err)
	}
	settled, err := m.Settle(t.Context(), key, state.SettleInput{AttemptID: b.AttemptID, Kind: contract.OutcomeSuccess, Served: &state.ServedRoute{Model: "winner", Domain: "mock", Known: true}, ScopeTTL: b.ScopeTTL})
	if err != nil || !settled.Applied {
		t.Fatalf("winning attempt could not settle: %+v %v", settled, err)
	}
}
