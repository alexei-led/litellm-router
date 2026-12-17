package state_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func TestConflictKeepsOnlyLateNewAskLease(t *testing.T) {
	for _, tc := range load[[]fixture.LateAskConflictVector](t, "vectors/late-ask-conflict.json") {
		t.Run(tc.Name, func(t *testing.T) {
			now := time.UnixMilli(1700000000000)
			in := input()
			var prior *state.Record
			switch tc.Point {
			case contract.ReasonLineageReset:
				prior = &state.Record{Lin: &contract.Lineage{C: in.Lineage.C + 1, H: in.Lineage.H}}
			case contract.ReasonReview:
				prior = &state.Record{N: new(uint64(1)), Lin: new(in.Lineage), Run: &contract.DomainRun{M: in.AliasDefault.M, D: in.AliasDefault.D}}
				in.Lineage.C++
				in.PrefixHash = func(int) (string, bool) { return in.Lineage.H, true }
				in.NewAsk, in.Continuation, in.ReviewEveryRequests = false, true, 2
			}
			rec, first := state.Begin(prior, in, now)
			if !first.AcquiredLease || first.Reason != tc.Point {
				t.Fatalf("%s did not acquire a fresh lease: %+v", tc.Point, first)
			}
			other := in
			other.NewAsk, other.Continuation = true, false
			other.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
			other.Lineage.C++
			other.PrefixHash = func(int) (string, bool) { return in.Lineage.H, true }
			wantReason := contract.ReasonLeaseBusy
			switch tc.Interleave {
			case "busy":
			case "reset":
				other.PrefixHash = nil
				wantReason = contract.ReasonLineageReset
			case "takeover":
				now = now.Add(in.LeaseTTL)
				wantReason = contract.ReasonNewAsk
			case "explicit":
				other.TablePin = true
				wantReason = contract.ReasonNewAsk
			default:
				t.Fatalf("unknown interleave %q", tc.Interleave)
			}
			rec, newer := state.Begin(&rec, other, now)
			if newer.Reason != wantReason {
				t.Fatalf("second ask: %s, want %s", newer.Reason, wantReason)
			}
			rec, result := state.Commit(rec, state.CommitInput{AttemptID: in.AttemptID, Ver: first.Ver, Point: first.Reason, KeepLease: tc.KeepLease, KeepLeaseOnConflict: tc.KeepLease}, now)
			retained := rec.Lease != nil && rec.Lease.A == in.AttemptID
			if !result.Conflict || result.RetainedLease != tc.Retain || retained != tc.Retain {
				t.Fatalf("conflict=%+v lease=%+v", result, rec.Lease)
			}
			in.ConflictRetry, in.LateAskRetry = true, result.RetainedLease
			rec, retry := state.Begin(&rec, in, now)
			p, staged := rec.Pend[in.AttemptID]
			if retry.Reason != contract.ReasonConflictReused || retry.RetainedLateAsk != tc.Retain || staged != tc.Retain || staged && (p.C != in.Lineage.C || p.Seq != 0) || rec.Lin.C != other.Lineage.C {
				t.Fatalf("retry=%s staged=%t pending=%+v lineage=%+v", retry.Reason, staged, p, rec.Lin)
			}
			advice := &contract.Rate{N: first.Seq, T: new(uint64(1)), K: 2, Tier: contract.TierLow, Act: contract.ActivityDocs, Conf: 1, P: contract.TierProbabilities{Low: 1}}
			after, rated := state.Rate(rec, state.RateInput{AttemptID: in.AttemptID, Rating: advice}, now)
			if rated.Stale == tc.Retain || after.Rate != nil || tc.Retain && !bool(after.Pend[in.AttemptID].R.Due) {
				t.Fatalf("rate=%+v pending=%+v durable=%+v", rated, after.Pend[in.AttemptID], after.Rate)
			}
			if !tc.Retain && !reflect.DeepEqual(rec, after) {
				t.Fatal("stale rating changed state")
			}
		})
	}
}

func TestNewerDecisionBetweenConflictAndRetryExpiresLease(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	in := input()
	in.Engine = contract.RolloutAuto
	rec, first := state.Begin(nil, in, now)
	other := in
	other.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	rec, pinned := state.Begin(&rec, other, now)
	if pinned.Mode != state.ModePinned || pinned.Pending.Seq == 0 {
		t.Fatalf("exact retry did not pin normally: %+v", pinned)
	}
	rec, commit := state.Commit(rec, state.CommitInput{AttemptID: in.AttemptID, Ver: first.Ver, Point: first.Reason, KeepLease: true, KeepLeaseOnConflict: true}, now)
	if !commit.RetainedLease {
		t.Fatal("pinned retry did not retain the older lease")
	}
	other.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	other.Auto.ExplicitTierPin = new(contract.TierLow)
	rec, newer := state.Begin(&rec, other, now)
	if newer.Reason != contract.ReasonPinModel || newer.AcquiredLease {
		t.Fatalf("newer explicit decision: %+v", newer)
	}
	in.ConflictRetry, in.LateAskRetry = true, true
	rec, retry := state.Begin(&rec, in, now)
	if retry.RetainedLateAsk || retry.Pending == nil || retry.Pending.Seq == 0 {
		t.Fatalf("superseded attempt should only stage an ordinary exact retry: %+v", retry)
	}
	_, rated := state.Rate(rec, state.RateInput{AttemptID: in.AttemptID}, now)
	if !rated.Stale {
		t.Fatal("superseded callback was not fenced")
	}
}

func TestNewerDecisionExpiresExistingLease(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	in := input()
	rec, first := state.Begin(nil, in, now)
	rec, commit := state.Commit(rec, state.CommitInput{AttemptID: in.AttemptID, Ver: first.Ver, Point: first.Reason, KeepLease: true, Pending: in.AliasDefault, PendingTTL: in.PendingTTL}, now)
	if commit.Conflict || rec.Lease == nil || rec.Lease.Exp <= uint64(now.UnixMilli()) {
		t.Fatal("first ask did not stage and keep the lease")
	}
	next := in
	next.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	next.TablePin = true
	next.Lineage.C++
	next.PrefixHash = func(int) (string, bool) { return in.Lineage.H, true }
	rec, pin := state.Begin(&rec, next, now)
	if pin.Mode != state.ModeDecide || pin.AcquiredLease || rec.Lease == nil || rec.Lease.A != in.AttemptID || rec.Lease.Exp != uint64(now.UnixMilli()) {
		t.Fatalf("newer decision did not expire the older lease: %+v", rec.Lease)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := state.DecodeRecord(data)
	if err != nil || !reflect.DeepEqual(decoded.Lease, rec.Lease) {
		t.Fatalf("existing lease format did not round-trip: %+v: %v", decoded.Lease, err)
	}
	after, rate := state.Rate(rec, state.RateInput{AttemptID: in.AttemptID, Rating: &contract.Rate{N: first.Seq}}, now)
	if !rate.Stale || !reflect.DeepEqual(after, rec) {
		t.Fatal("expired lease made a late write to a live pending entry")
	}
	next.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	next.Lineage.C++
	next.TablePin = false
	_, decide := state.Begin(&after, next, now)
	if !decide.AcquiredLease || decide.Record.Lease.A != next.AttemptID {
		t.Fatal("next ask did not take the expired lease")
	}
}

func retainedFirstAsk(t *testing.T, engine contract.RolloutEngine, now time.Time) (state.Record, state.BeginInput, *contract.Rate) {
	t.Helper()
	a := input()
	a.Engine = engine
	rec, first := state.Begin(nil, a, now)
	next := a
	next.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	next.Lineage.C++
	next.PrefixHash = func(int) (string, bool) { return a.Lineage.H, true }
	rec, busy := state.Begin(&rec, next, now)
	if !first.AcquiredLease || busy.Reason != contract.ReasonLeaseBusy || busy.Pending == nil || busy.Pending.Seq == 0 {
		t.Fatalf("first lease / concurrent pinned ask: %+v / %+v", first, busy)
	}
	rec, conflicted := state.Commit(rec, state.CommitInput{AttemptID: a.AttemptID, Ver: first.Ver, Point: first.Reason, KeepLease: true, KeepLeaseOnConflict: true}, now)
	a.ConflictRetry, a.LateAskRetry = true, conflicted.RetainedLease
	rec, retry := state.Begin(&rec, a, now)
	if p, ok := rec.Pend[a.AttemptID]; !ok || p.Seq != 0 || !retry.RetainedLateAsk {
		t.Fatalf("late retry did not stage rating-only work: %+v", retry)
	}
	advice := &contract.Rate{N: first.Seq, T: new(uint64(1)), K: 2, Tier: contract.TierLow, Act: contract.ActivityDocs, Conf: 1, P: contract.TierProbabilities{Low: 1}}
	return rec, next, advice
}

func TestContinuationKeepsRetainedNewAskLease(t *testing.T) {
	for _, reason := range []contract.Reason{contract.ReasonEscalation, contract.ReasonLeaseBusy} {
		t.Run(string(reason), func(t *testing.T) {
			now := time.UnixMilli(1700000000000)
			rec, next, advice := retainedFirstAsk(t, contract.RolloutTable, now)
			lease := *rec.Lease
			next.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
			next.Lineage.C++
			next.NewAsk, next.Continuation = false, true
			if reason == contract.ReasonEscalation {
				next.RepeatedFailure = &contract.FailureSeen{Signature: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
			} else {
				next.ReviewEveryRequests = 4 // This continuation is request four.
			}
			rec, continued := state.Begin(&rec, next, now)
			if continued.Reason != reason || continued.AcquiredLease || !reflect.DeepEqual(rec.Lease, &lease) {
				t.Fatalf("continuation superseded the older ask: reason=%s lease=%+v", continued.Reason, rec.Lease)
			}
			if reason == contract.ReasonEscalation {
				var result state.CommitResult
				rec, result = state.Commit(rec, state.CommitInput{AttemptID: next.AttemptID, Ver: continued.Ver, Point: reason,
					Pending: next.AliasDefault, PendingTTL: next.PendingTTL, Escalation: &state.Escalation{Failure: *next.RepeatedFailure}}, now)
				if result.Conflict || !reflect.DeepEqual(rec.Lease, &lease) {
					t.Fatal("unconsumed escalation changed the lease")
				}
			}
			rec, rated := state.Rate(rec, state.RateInput{AttemptID: attempt, Rating: advice}, now)
			rec, _ = state.Settle(rec, state.SettleInput{AttemptID: attempt, Kind: contract.OutcomeSuccess}, now)
			if rated.Stale || rec.Rate == nil || !bool(rec.Rate.Due) || rec.Rate.N != advice.N {
				t.Fatalf("old ask advice did not become due: %+v", rec.Rate)
			}
			next.AttemptID = "018bcfe5-6800-7000-8000-000000000004"
			next.Lineage.C++
			_, late := state.Begin(&rec, next, now)
			if late.Reason != contract.ReasonLateRating {
				t.Fatalf("next continuation did not use the advice: %s", late.Reason)
			}
		})
	}
}

func TestLateRatingContinuationPreservesHeldLease(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	rec, ask, advice := retainedFirstAsk(t, contract.RolloutTable, now)
	rec, rated := state.Rate(rec, state.RateInput{AttemptID: attempt, Rating: advice}, now)
	rec, _ = state.Settle(rec, state.SettleInput{AttemptID: attempt, Kind: contract.OutcomeSuccess}, now)
	if rated.Stale || rec.Rate == nil || !bool(rec.Rate.Due) {
		t.Fatal("expected due advice from the successful first ask")
	}
	ask.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	ask.Lineage.C++
	rec, newer := state.Begin(&rec, ask, now)
	if !newer.AcquiredLease || rec.Lease.A != ask.AttemptID {
		t.Fatal("newer ask did not start a classifier call")
	}
	lease := *rec.Lease
	continuation := ask
	continuation.AttemptID = "018bcfe5-6800-7000-8000-000000000004"
	continuation.Lineage.C++
	continuation.NewAsk, continuation.Continuation = false, true
	rec, late := state.Begin(&rec, continuation, now)
	if late.Mode != state.ModeDecide || late.Reason != contract.ReasonLateRating || late.AcquiredLease || !reflect.DeepEqual(rec.Lease, &lease) {
		t.Fatalf("late-rating continuation changed the ask's lease: reason=%s lease=%+v", late.Reason, rec.Lease)
	}
	rec, committed := state.Commit(rec, state.CommitInput{AttemptID: continuation.AttemptID, Ver: late.Ver, Point: late.Reason,
		Pending: continuation.AliasDefault, PendingTTL: continuation.PendingTTL}, now)
	if committed.Conflict || rec.Rate == nil || bool(rec.Rate.Due) || !reflect.DeepEqual(rec.Lease, &lease) {
		t.Fatalf("consuming due advice changed the ask's lease: rate=%+v lease=%+v", rec.Rate, rec.Lease)
	}
}

func TestNewAskWithLeaseClearsStagedRatingOnlyDue(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	rec, next, oldAdvice := retainedFirstAsk(t, contract.RolloutTable, now)
	rec, rated := state.Rate(rec, state.RateInput{AttemptID: attempt, Rating: oldAdvice}, now)
	if p := rec.Pend[attempt]; rated.Stale || p.R == nil || !bool(p.R.Due) {
		t.Fatalf("old advice was not staged as due: %+v", p)
	}
	next.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	next.Lineage.C++
	rec, newer := state.Begin(&rec, next, now)
	if newer.Reason != contract.ReasonNewAsk || !newer.AcquiredLease {
		t.Fatalf("newer ask did not acquire the free lease: %+v", newer)
	}
	rec, committed := state.Commit(rec, state.CommitInput{AttemptID: next.AttemptID, Ver: newer.Ver, Point: newer.Reason,
		Pending: next.AliasDefault, PendingTTL: next.PendingTTL, KeepLease: true}, now)
	rec, _ = state.Settle(rec, state.SettleInput{AttemptID: attempt, Kind: contract.OutcomeSuccess}, now)
	if committed.Conflict || !reflect.DeepEqual(rec.Rate, oldAdvice) {
		t.Fatalf("new ask must retain the old rating without due: rate=%+v", rec.Rate)
	}
	continuation := next
	continuation.AttemptID = "018bcfe5-6800-7000-8000-000000000004"
	continuation.Lineage.C++
	continuation.NewAsk, continuation.Continuation = false, true
	rec, pinned := state.Begin(&rec, continuation, now)
	if pinned.Reason != contract.ReasonPinned {
		t.Fatalf("continuation used superseded advice: %s", pinned.Reason)
	}
	newAdvice := *oldAdvice
	newAdvice.N, newAdvice.T = newer.Seq, new(rec.Vote.T)
	rec, rated = state.Rate(rec, state.RateInput{AttemptID: next.AttemptID, Rating: &newAdvice}, now)
	rec, _ = state.Settle(rec, state.SettleInput{AttemptID: next.AttemptID, Kind: contract.OutcomeSuccess}, now)
	if rated.Stale || rec.Rate == nil || !bool(rec.Rate.Due) || rec.Rate.N != newer.Seq {
		t.Fatalf("newer ask lost its own late advice: %+v", rec.Rate)
	}
}

func TestNoLeaseCommitClearsOnlyStagedRatingOnlyDue(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		t.Run(string(engine), func(t *testing.T) {
			now := time.UnixMilli(1700000000000)
			rec, next, advice := retainedFirstAsk(t, engine, now)
			vote := &contract.VoteAdd{Add: advice.Tier, K: advice.K, N: advice.N}
			rec, rated := state.Rate(rec, state.RateInput{AttemptID: attempt, Rating: advice, Vote: vote}, now)
			staged := rec.Pend[attempt]
			if rated.Stale || staged.R == nil || !bool(staged.R.Due) || rec.Rate != nil {
				t.Fatalf("advice was not staged as due: %+v", staged)
			}
			// Positive control: ordinary staged advice keeps its due bit.
			ordinaryID := next.AttemptID
			ordinary := rec.Pend[ordinaryID]
			ordinary.R, ordinary.V = staged.R, staged.V
			rec.Pend[ordinaryID] = ordinary
			next.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
			next.Lineage.C++
			next.TablePin = true
			next.Auto.ExplicitTierPin = new(contract.TierLow)
			rec, pin := state.Begin(&rec, next, now)
			if pin.Mode != state.ModeDecide || pin.AcquiredLease {
				t.Fatalf("expected a newer no-lease decision: %+v", pin)
			}
			in := state.CommitInput{AttemptID: next.AttemptID, Ver: pin.Ver, Point: pin.Reason, Pending: next.AliasDefault, PendingTTL: next.PendingTTL}
			if engine == contract.RolloutAuto {
				in.Auto = &state.AutoCommitInput{}
			}
			rec, committed := state.Commit(rec, in, now)
			if p := rec.Pend[attempt]; committed.Conflict || p.R == nil || bool(p.R.Due) || !reflect.DeepEqual(p.V, vote) || !reflect.DeepEqual(rec.Pend[ordinaryID], ordinary) || !bool(staged.R.Due) {
				t.Fatalf("no-lease commit must clear only rating-only due: %+v", rec.Pend)
			}
			rec, _ = state.Settle(rec, state.SettleInput{AttemptID: attempt, Kind: contract.OutcomeSuccess}, now)
			if !reflect.DeepEqual(rec.Rate, advice) || len(rec.Vote.L) != 1 || rec.Vote.L[0].N != advice.N {
				t.Fatalf("success did not retain the old rating and vote: rate=%+v vote=%+v", rec.Rate, rec.Vote)
			}
			next.AttemptID = "018bcfe5-6800-7000-8000-000000000004"
			next.Lineage.C++
			next.NewAsk, next.Continuation, next.TablePin = false, true, false
			next.Auto.ExplicitTierPin = nil
			_, continuation := state.Begin(&rec, next, now)
			if continuation.Reason != contract.ReasonPinned {
				t.Fatalf("continuation unexpectedly used old advice: %s", continuation.Reason)
			}
		})
	}
}

func TestFirstAskAdviceDoesNotCrossEngineSwitch(t *testing.T) {
	for _, engines := range [][2]contract.RolloutEngine{{contract.RolloutTable, contract.RolloutAuto}, {contract.RolloutAuto, contract.RolloutTable}} {
		t.Run(string(engines[0])+" to "+string(engines[1]), func(t *testing.T) {
			now := time.UnixMilli(1700000000000)
			rec, next, advice := retainedFirstAsk(t, engines[0], now)
			data, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			rec, err = state.DecodeRecord(data)
			if err != nil {
				t.Fatalf("decode pending engine marker: %v", err)
			}
			next.Engine = engines[1]
			next.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
			next.Lineage.C++
			next.NewAsk, next.Continuation = false, true
			rec, switched := state.Begin(&rec, next, now)
			if !switched.NewAsk || !switched.AcquiredLease || rec.Lease.A != next.AttemptID || len(rec.Pend) != 0 {
				t.Fatalf("new engine did not discard pending work: %+v", switched)
			}
			after, rated := state.Rate(rec, state.RateInput{AttemptID: attempt, Rating: advice}, now)
			if !rated.Stale || !reflect.DeepEqual(after, rec) {
				t.Fatalf("old engine applied advice: %+v", rated)
			}
		})
	}
}

func TestFailedTableRatingDoesNotMarkEngine(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	rec, next, _ := retainedFirstAsk(t, contract.RolloutTable, now)
	rec, failed := state.Rate(rec, state.RateInput{AttemptID: attempt}, now)
	if failed.Stale || rec.Lease != nil || rec.Pend[attempt].R != nil || rec.Vote.T != 0 {
		t.Fatalf("expected only an empty rating-only entry after failure: %+v", rec)
	}
	winner := rec.Pend[next.AttemptID]
	winnerID := next.AttemptID
	next.Engine = contract.RolloutAuto
	next.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	next.Lineage.C++
	next.NewAsk, next.Continuation = false, true
	rec, continued := state.Begin(&rec, next, now)
	if continued.NewAsk || continued.AcquiredLease || continued.Reason != contract.ReasonPinned || !reflect.DeepEqual(rec.Pend[winnerID], winner) {
		t.Fatalf("failed callback marked Table and discarded a newer route: %+v", continued)
	}
}

func TestEngineSwitchDiscardsSettledTableFirstAskAdvice(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	rec, next, advice := retainedFirstAsk(t, contract.RolloutTable, now)
	rec, rated := state.Rate(rec, state.RateInput{AttemptID: attempt, Rating: advice, Vote: &contract.VoteAdd{N: advice.N, Add: advice.Tier, K: advice.K}}, now)
	rec, settled := state.Settle(rec, state.SettleInput{AttemptID: attempt, Kind: contract.OutcomeSuccess}, now)
	if rated.Stale || !settled.Applied || rec.Lease != nil || rec.Vote.T != 0 || rec.Rate == nil || !bool(rec.Rate.Due) || len(rec.Vote.L) != 1 {
		t.Fatalf("expected due Table advice without a decision commit: rate=%+v vote=%+v", rec.Rate, rec.Vote)
	}
	next.Engine = contract.RolloutAuto
	next.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	next.Lineage.C++
	next.NewAsk, next.Continuation = false, true
	rec, fresh := state.Begin(&rec, next, now)
	if !fresh.NewAsk || !fresh.AcquiredLease || rec.Rate != nil || len(rec.Vote.L) != 0 {
		t.Fatalf("Auto inherited incompatible Table advice: %+v", fresh)
	}
}

func TestEngineSwitchBeforeFirstAskConflictKeepsNewRoute(t *testing.T) {
	for _, tc := range []struct {
		name     string
		from, to contract.RolloutEngine
		extend   bool
	}{
		{"Table to Auto, extension", contract.RolloutTable, contract.RolloutAuto, true},
		{"Auto to Table, extension", contract.RolloutAuto, contract.RolloutTable, true},
		{"Table to Auto, same turn", contract.RolloutTable, contract.RolloutAuto, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.UnixMilli(1700000000000)
			a := input()
			a.Engine = tc.from
			rec, first := state.Begin(nil, a, now)
			b := a
			b.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
			b.Engine = tc.to
			if tc.extend {
				b.Lineage.C++
			}
			b.PrefixHash = func(int) (string, bool) { return a.Lineage.H, true }
			rec, newer := state.Begin(&rec, b, now)
			if !first.AcquiredLease || !newer.AcquiredLease || rec.Lease.A != b.AttemptID {
				t.Fatalf("new engine did not take over the lease: %+v", newer)
			}
			commit := state.CommitInput{AttemptID: b.AttemptID, Ver: newer.Ver, Point: newer.Reason, Pending: b.AliasDefault, PendingTTL: b.PendingTTL}
			if b.Engine == contract.RolloutAuto {
				commit.Auto = &state.AutoCommitInput{}
			}
			rec, result := state.Commit(rec, commit, now)
			winner := rec.Pend[b.AttemptID]
			if result.Conflict || winner.Seq == 0 {
				t.Fatalf("new engine did not stage its route: %+v", result)
			}
			rec, loser := state.Commit(rec, state.CommitInput{AttemptID: a.AttemptID, Ver: first.Ver, Point: first.Reason, KeepLease: true, KeepLeaseOnConflict: true}, now)
			a.ConflictRetry, a.LateAskRetry = true, loser.RetainedLease
			rec, retry := state.Begin(&rec, a, now)
			_, stagedOld := rec.Pend[a.AttemptID]
			if !loser.Conflict || loser.RetainedLease || retry.RetainedLateAsk || stagedOld || !reflect.DeepEqual(rec.Pend[b.AttemptID], winner) {
				t.Fatalf("stale retry affected the newer engine's route: %+v", retry)
			}
			after, rate := state.Rate(rec, state.RateInput{AttemptID: a.AttemptID, Rating: &contract.Rate{N: first.Seq}}, now)
			if !rate.Stale || !reflect.DeepEqual(rec, after) {
				t.Fatal("old engine's callback was not fenced")
			}
			c := b
			c.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
			c.Lineage.C++
			c.NewAsk, c.Continuation = false, true
			rec, continued := state.Begin(&rec, c, now)
			if continued.Reason != contract.ReasonPinned || !reflect.DeepEqual(rec.Pend[b.AttemptID], winner) {
				t.Fatalf("next continuation lost the newer pending route: %+v", continued)
			}
			_, settled := state.Settle(rec, state.SettleInput{AttemptID: b.AttemptID, Kind: contract.OutcomeSuccess}, now)
			if !settled.Applied {
				t.Fatal("newer route could not settle after the older retry")
			}
		})
	}
}

func TestExpiredUnmarkedLeaseDoesNotResetAuto(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	a := input()
	// A pre-D61 Auto sidecar could leave only the lease and an alias route.
	rec, _ := state.Begin(nil, a, now)
	b := a
	b.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	b.Lineage.C++
	b.PrefixHash = func(int) (string, bool) { return a.Lineage.H, true }
	rec, _ = state.Begin(&rec, b, now)
	b.Engine = contract.RolloutAuto
	b.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	b.Lineage.C++
	b.NewAsk, b.Continuation = false, true
	_, continued := state.Begin(&rec, b, now.Add(a.LeaseTTL))
	if continued.Reason != contract.ReasonPinned || continued.NewAsk || continued.AcquiredLease {
		t.Fatalf("expired lease still identified a different engine: %+v", continued)
	}
}

func firstReviewAfterOnTimeConflict(t *testing.T, engine contract.RolloutEngine, now time.Time) (state.Record, state.BeginInput, *contract.Rate) {
	t.Helper()
	a := input()
	a.Engine, a.ReviewEveryRequests = engine, 4
	rec, first := state.Begin(nil, a, now)
	b := a
	b.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	b.Lineage.C++
	b.PrefixHash = func(int) (string, bool) { return a.Lineage.H, true }
	rec, busy := state.Begin(&rec, b, now)
	rec, loser := state.Commit(rec, state.CommitInput{AttemptID: a.AttemptID, Ver: first.Ver, Point: first.Reason}, now)
	if busy.Reason != contract.ReasonLeaseBusy || !loser.Conflict || loser.RetainedLease {
		t.Fatalf("expected a pinned conflict without retaining the lease: %s %+v", busy.Reason, loser)
	}
	a.ConflictRetry = true
	rec, _ = state.Begin(&rec, a, now)
	b.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	b.Lineage.C++
	b.NewAsk, b.Continuation = false, true
	rec, review := state.Begin(&rec, b, now)
	if review.Reason != contract.ReasonReview || review.Seq != 4 || rec.Vote.T != 0 {
		t.Fatalf("request four should review without ticking: %+v", review)
	}
	in := state.CommitInput{AttemptID: b.AttemptID, Ver: review.Ver, Point: review.Reason, Pending: b.AliasDefault, PendingTTL: b.PendingTTL}
	if engine == contract.RolloutAuto {
		in.Auto = &state.AutoCommitInput{}
	}
	rec, committed := state.Commit(rec, in, now)
	if committed.Conflict {
		t.Fatal("first review did not commit")
	}
	advice := &contract.Rate{N: review.Seq, Obs: new(b.Lineage.C), K: 2, Tier: contract.TierLow, Act: contract.ActivityDocs, Conf: 1, P: contract.TierProbabilities{Low: 1}}
	return rec, b, advice
}

func TestAutoFirstReviewAfterOnTimeConflict(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	rec, b, advice := firstReviewAfterOnTimeConflict(t, contract.RolloutAuto, now)
	rec, _ = state.Settle(rec, state.SettleInput{AttemptID: b.AttemptID, Kind: contract.OutcomeSuccess}, now)
	rec, rated := state.Rate(rec, state.RateInput{AttemptID: b.AttemptID, Rating: advice}, now)
	if rated.Stale || rec.Rate == nil || !bool(rec.Rate.Due) {
		t.Fatalf("first review did not publish due advice: %+v", rec.Rate)
	}
	b.AttemptID = "018bcfe5-6800-7000-8000-000000000004"
	b.Lineage.C++
	_, resumed := state.Begin(&rec, b, now)
	if resumed.Reason != contract.ReasonLateRating || resumed.AcquiredLease || resumed.LateRating == nil || resumed.LateRating.N != advice.N {
		t.Fatalf("Auto continuation lost its own first review: %+v", resumed)
	}
}

func TestAutoDoesNotInheritTableFirstReview(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	rec, b, advice := firstReviewAfterOnTimeConflict(t, contract.RolloutTable, now)
	rec, rated := state.Rate(rec, state.RateInput{AttemptID: b.AttemptID, Rating: advice}, now)
	if staged := rec.Pend[b.AttemptID].R; rated.Stale || staged == nil || staged.T != nil || !bool(staged.Due) || rec.Lease != nil || rec.Vote.T != 0 {
		t.Fatalf("expected only the unmarked Table review as engine evidence: %+v", rec)
	}
	settled, outcome := state.Settle(rec, state.SettleInput{AttemptID: b.AttemptID, Kind: contract.OutcomeSuccess}, now)
	if !outcome.Applied || settled.Rate == nil || settled.Rate.T != nil {
		t.Fatalf("review advice did not settle: %+v", settled.Rate)
	}
	for _, tc := range []struct {
		name string
		rec  state.Record
	}{{"staged", rec}, {"settled", settled}} {
		t.Run(tc.name, func(t *testing.T) {
			c := b
			c.Engine = contract.RolloutAuto
			c.AttemptID = "018bcfe5-6800-7000-8000-000000000004"
			c.Lineage.C++
			after, switched := state.Begin(&tc.rec, c, now)
			if switched.Reason != contract.ReasonNewAsk || !switched.AcquiredLease || after.Rate != nil || len(after.Pend) != 0 {
				t.Fatalf("Auto inherited Table review work: %+v", switched)
			}
		})
	}
}

func TestPendingCapEvictsRatingOnlyFirst(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	rec, next, _ := retainedFirstAsk(t, contract.RolloutTable, now)
	for _, id := range []string{"018bcfe5-6800-7000-8000-000000000003", "018bcfe5-6800-7000-8000-000000000004", "018bcfe5-6800-7000-8000-000000000005"} {
		next.AttemptID = id
		var retry state.BeginResult
		rec, retry = state.Begin(&rec, next, now)
		if retry.Pending == nil || retry.Pending.Seq == 0 {
			t.Fatalf("ordinary retry did not stage a route: %+v", retry)
		}
	}
	_, keptOld := rec.Pend[attempt]
	oldestRoute := rec.Pend["018bcfe5-6800-7000-8000-000000000002"]
	if keptOld || len(rec.Pend) != 4 || oldestRoute.Seq == 0 {
		t.Fatalf("cap did not evict rating-only work before a real route: %+v", rec.Pend)
	}
}

func TestLeaseHeldUntilExpiry(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	m := state.NewMemory(func() time.Time { return now })
	in := input()
	open := begin(t, m, in)
	if !open.AcquiredLease {
		t.Fatal("first ask did not acquire lease")
	}
	in.PrefixHash = func(int) (string, bool) { return in.Lineage.H, true }
	in.Lineage.C++
	in.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	busy := begin(t, m, in)
	if busy.Reason != contract.ReasonLeaseBusy || busy.AcquiredLease || busy.Record.Lease.A != attempt || busy.Pending == nil {
		t.Fatalf("busy lease overwritten: %+v", busy)
	}
	now = now.Add(in.LeaseTTL)
	in.Lineage.C++
	in.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	fresh := begin(t, m, in)
	if !fresh.AcquiredLease || fresh.Record.Lease.A != in.AttemptID {
		t.Fatalf("could not replace expired lease: %+v", fresh)
	}
}

func TestRateWithExpiredPendingClearsOnlyOwnLease(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	in := input()
	in.LeaseTTL = 20 * time.Second
	r, b := state.Begin(nil, in, now)
	r, _ = state.Commit(r, state.CommitInput{AttemptID: in.AttemptID, Ver: b.Ver, Point: b.Reason, KeepLease: true, Pending: in.AliasDefault, PendingTTL: in.PendingTTL}, now)
	after, res := state.Rate(r, state.RateInput{AttemptID: in.AttemptID, Rating: &contract.Rate{N: 1, K: 2}}, now.Add(in.PendingTTL))
	if !res.Stale || after.Lease != nil || after.Rate != nil || after.Pend[in.AttemptID].R != nil || *after.Ver != *r.Ver+1 {
		t.Fatalf("expired pending rating applied: %+v %+v", after, res)
	}
}

func TestSameLineageRetryDoesNotResurrectOlderPending(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	in := input()
	r, b := state.Begin(nil, in, now)
	r, _ = state.Commit(r, state.CommitInput{AttemptID: attempt, Ver: b.Ver, Point: b.Reason, Pending: in.AliasDefault, PendingTTL: in.PendingTTL}, now)
	in.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	r, _ = state.Begin(&r, in, now)
	r, _ = state.Settle(r, state.SettleInput{AttemptID: in.AttemptID, Kind: contract.OutcomeSuccess, Served: &state.ServedRoute{Model: "fallback", Domain: "mock"}}, now)
	in.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	_, b = state.Begin(&r, in, now)
	if b.Pending == nil || b.Pending.M != "fallback" {
		t.Fatalf("retry resurrected an older proposal: %+v", b)
	}
}

func TestLateAskVoteUsesOriginalHoldClock(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	r := state.Record{
		Ver: new(uint64(2)), Lease: &contract.Lease{A: attempt, Exp: uint64(now.Add(time.Minute).UnixMilli()), OK: new(uint8(1))},
		Vote: &contract.Vote{T: 8, L: []contract.VoteEntry{}}, Fail: &contract.Failure{Hold: 7},
	}
	after, result := state.Rate(r, state.RateInput{
		AttemptID: attempt,
		Rating:    &contract.Rate{N: 11, K: 2, T: new(uint64(7)), Tier: contract.TierLow, Act: contract.ActivityCode, Conf: 1, P: contract.TierProbabilities{Low: 1}},
		Vote:      &contract.VoteAdd{N: 11, K: 2, Add: contract.TierLow},
	}, now)
	if result.Stale || after.Rate == nil || !bool(after.Rate.Due) || !reflect.DeepEqual(after.Vote, r.Vote) {
		t.Fatalf("late ask used newer vote clock: %+v %+v", after, result)
	}
}

func TestDisabledReviewsLeaveDeferralWithoutLaunching(t *testing.T) {
	f := load[fixture.RouteCase](t, "route/review-deferred.json")
	r := f.Given.State
	in := input()
	in.NewAsk, in.Continuation, in.ReviewEveryRequests = false, true, 0
	in.Lineage.C, in.PrefixHash = r.Lin.C+1, func(int) (string, bool) { return r.Lin.H, true }
	_, b := state.Begin(r, in, time.UnixMilli(1700000000000))
	if b.Reason != contract.ReasonPinned || b.AcquiredLease || *b.Record.RD != 1 {
		t.Fatalf("disabled review used rd: %+v", b)
	}
}
