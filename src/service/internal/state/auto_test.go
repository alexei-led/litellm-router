package state_test

import (
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func TestDD13AutoSnapshotSettlement(t *testing.T) {
	r := load[state.Record](t, "auto-snapshot.json")
	r.Pin = nil // Simulate an older writer without selection-time proposals.
	before := string(jsonBytes(t, r))
	want := *r.Auto
	want.Obs = new(uint64(8)) // A pre-D69 pending payload cannot replay demand on success.
	for _, tc := range []struct {
		name    string
		kind    contract.OutcomeKind
		applied bool
		after   *contract.AutoState
	}{
		{"selected", contract.OutcomeSuccess, true, &want},
		{"failure", contract.OutcomeFailure, false, r.Auto},
		{"rejected", contract.OutcomeApplyRejected, true, r.Auto},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, res := state.Settle(r, state.SettleInput{
				AttemptID: attempt, Kind: tc.kind,
				Served: &state.ServedRoute{Model: "route-small", Domain: "mock-a", Known: true},
			}, time.UnixMilli(1700000000000))
			if res.Applied != tc.applied || string(jsonBytes(t, out.Auto)) != string(jsonBytes(t, tc.after)) {
				t.Fatalf("Auto payload after %s: %s", tc.kind, jsonBytes(t, out.Auto))
			}
			if string(jsonBytes(t, r)) != before {
				t.Fatal("settlement mutated the input fixture")
			}
			if !res.Applied && string(jsonBytes(t, out.Pend)) != string(jsonBytes(t, r.Pend)) {
				t.Fatal("failed outcome changed pending field bytes")
			}
		})
	}
}

func TestSuccessCannotAcknowledgeUnrelatedMarkers(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*state.Record, *contract.Pending, *state.ServedRoute)
	}{
		{"unknown attribution", func(_ *state.Record, _ *contract.Pending, s *state.ServedRoute) { s.Known = false }},
		{"newer pin", func(r *state.Record, _ *contract.Pending, _ *state.ServedRoute) { r.Pin.Seq++ }},
		{"newer change", func(r *state.Record, _ *contract.Pending, _ *state.ServedRoute) { r.Auto.CE.Value.N++ }},
		{"newer markers", func(r *state.Record, _ *contract.Pending, _ *state.ServedRoute) {
			r.Auto.EP.Value, r.Auto.FB.Value = new(uint64(9)), new(uint64(10))
		}},
		{"shadow", func(_ *state.Record, p *contract.Pending, _ *state.ServedRoute) { p.AutoShadow = true }},
		{"recovery", func(_ *state.Record, p *contract.Pending, _ *state.ServedRoute) { p.AutoRecovery = true }},
		{"passthrough", func(_ *state.Record, p *contract.Pending, _ *state.ServedRoute) { p.PT = true }},
		{"fallback", func(_ *state.Record, _ *contract.Pending, s *state.ServedRoute) { s.Model = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := load[state.Record](t, "auto-snapshot.json")
			p := r.Pend[attempt]
			p.A = &contract.AutoPending{Change: p.A.Change}
			p.A.Esc, p.A.FB = new(uint64(6)), new(uint64(7))
			r.Auto.EP.Value, r.Auto.FB.Value = new(uint64(6)), new(uint64(7))
			served := &state.ServedRoute{Model: p.M, Domain: p.D, Known: true}
			tc.edit(&r, &p, served)
			r.Pend[attempt] = p
			wantEP, wantFB := *r.Auto.EP.Value, *r.Auto.FB.Value
			if served.Model != p.M {
				wantFB = p.Seq
			}
			out, _ := state.Settle(r, state.SettleInput{
				AttemptID: attempt, Kind: contract.OutcomeSuccess, Served: served,
			}, time.UnixMilli(1700000000000))
			if out.Auto.EP.Value == nil || *out.Auto.EP.Value != wantEP || out.Auto.FB.Value == nil || *out.Auto.FB.Value != wantFB {
				t.Fatal("success cleared an unrelated marker")
			}
		})
	}
}

func TestFailureCannotInvalidateAnotherChangeAtSameSequence(t *testing.T) {
	r := load[state.Record](t, "auto-snapshot.json")
	p := r.Pend[attempt]
	p.A.Change = &contract.AutoPendingChange{CE: 4}
	r.Pin = &contract.Pin{M: p.M, E: p.E, Seq: p.Seq, Proposal: &contract.Proposal{N: p.Seq, CE: 5}}
	before := string(jsonBytes(t, r))
	out, result := state.Settle(r, state.SettleInput{AttemptID: attempt, Kind: contract.OutcomeFailure}, time.UnixMilli(1700000000000))
	if result.Applied || string(jsonBytes(t, out)) != before {
		t.Fatalf("mismatched change fence invalidated the pin: %+v", out.Pin)
	}
}

func TestAutoHorizonSaturationAndExpiry(t *testing.T) {
	r := load[state.Record](t, "auto-snapshot.json")
	r.Auto.Horizon.Count = ^uint32(0)
	now := time.UnixMilli(1700000000000)
	m := state.NewMemory(func() time.Time { return now })
	m.Put([32]byte{1}, r, time.Minute)
	in := input()
	in.NewAsk, in.Continuation, in.Engine, in.Auto.AdaptiveEconomics = false, true, contract.RolloutAuto, true
	if got := begin(t, m, in).Record.Auto.Horizon; got == nil || got.Count != ^uint32(0) {
		t.Fatalf("saturation: %+v", got)
	}
	now = now.Add(2 * time.Minute)
	in.NewAsk, in.Continuation = true, false
	if begin(t, m, in).Record.Auto.Horizon != nil {
		t.Fatal("expired scope retained history")
	}
}

func TestAutoHorizonSelectionFence(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	for _, tc := range []struct {
		name string
		edit func(*state.CommitInput)
	}{
		{"selected", nil},
		{"disabled", func(i *state.CommitInput) { i.Auto.AdaptiveEconomics = false }},
		{"shadow", func(i *state.CommitInput) { i.Auto.Shadow = true; i.Pending.PT = true }},
		{"passthrough", func(i *state.CommitInput) { i.Pending.PT = true }},
		{"keyword", func(i *state.CommitInput) {
			i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh, KW: new("maxthink")}
		}},
		{"late", func(i *state.CommitInput) { i.Point = contract.ReasonLateRating }},
		{"unclassified", func(i *state.CommitInput) { i.Auto.Advice = nil }},
		{"retry", func(i *state.CommitInput) { i.Auto.Retry = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := input()
			in.Engine = contract.RolloutAuto
			commit := state.CommitInput{AttemptID: in.AttemptID, Point: contract.ReasonNewAsk, Pending: in.AliasDefault, PendingTTL: in.PendingTTL,
				Auto: &state.AutoCommitInput{AdaptiveEconomics: true, Advice: &state.AutoAdvice{Phase: contract.PhaseReason}}}
			if tc.edit != nil {
				tc.edit(&commit)
			}
			in.Auto.AdaptiveEconomics, in.Shadow = commit.Auto.AdaptiveEconomics, commit.Auto.Shadow
			r, b := state.Begin(nil, in, now)
			commit.Ver = b.Ver
			r, res := state.Commit(r, commit, now)
			if res.Conflict || (r.Auto.Horizon != nil) != (tc.edit == nil) {
				t.Fatalf("unexpected history: %+v", r.Auto.Horizon)
			}
			if tc.edit == nil {
				in.Engine = contract.RolloutTable
				table, _ := state.Begin(&r, in, now)
				if table.Auto != nil {
					t.Fatal("engine switch retained Auto history")
				}
			}
		})
	}
}
