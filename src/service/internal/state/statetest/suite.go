// Package statetest exercises the same Store contract on each backend. Only
// test files may import it. Clock advancement belongs in backend tests.
package statetest

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

// Run checks §7.3 through the Store interface, with a fresh store per case.
func Run(t *testing.T, newStore func(t *testing.T, now func() time.Time) state.Store) {
	t.Helper()
	for _, tc := range []struct {
		name string
		test func(scenario)
	}{
		{"LineageRows", lineageRows},
		{"TableResetRetryTurn", func(h scenario) { resetRetryTurn(h, contract.RolloutTable) }},
		{"AutoResetRetryTurn", func(h scenario) { resetRetryTurn(h, contract.RolloutAuto) }},
		{"ClaimEvent", claimEvent},
		{"RestagePinnedRoute", restagePinnedRoute},
		{"DuplicateReversedAndLostOutcomes", outcomes},
		{"ConflictRetriesOnceAndKeepsDue", conflict},
		{"LateRateBeforeAndAfterSuccess", lateRate},
		{"LateRateAfterRejectionResetFailureEvictionOrLoser", staleRates},
		{"ReviewClockAndHoldInclusive", reviewClock},
		{"DueDefersReviewAtFourteenAndLaunchesAtFifteen", deferredReview},
		{"EveryRequestReviewsAndConsumesAlternately", alternatingReview},
		{"EscalationResetsBeforeSettlementAndFencesOldVotes", escalation},
		{"UnconsumedFailureFencesOnlyThatSignature", seenFailure},
		{"VoteCapsInEitherSettlementOrder", voteCaps},
		{"NoVoteOnOverridesUncertainOrMissingAdvice", noVote},
		{"DwellOnSettledPairChangesAndRepeats", dwell},
		{"PendingProvenanceAndCacheLimits", limits},
		{"EffortReplayRejectionFence", effortReplayRejectionFence},
		{"PinOrdinalAndProvenanceDomain", domainBoundary},
		{"ContinuationUsesNewestUnsettledRoute", provisionalPin},
		{"TenantAndCallerIsolation", isolation},
		{"AutoInitializationAndCatalogReload", autoInitialization},
		{"AutoProposalOwnership", autoProposalOwnership},
		{"AutoHorizon", autoHorizon},
		{"AutoSupersededEscalation", autoSupersededEscalation},
		{"AutoConcurrentSelections", autoConcurrentSelections},
		{"AutoConcurrentLeaseFreePassthrough", autoConcurrentLeaseFreePassthrough},
		{"AutoShadowRetryKeepsPendingTableLearning", autoShadowRetryKeepsPendingTableLearning},
		{"AutoShadowBusyAfterRecoveryKeepsLease", func(h scenario) { autoShadowBusyAfterRecoveryKeepsLease(h, false) }},
		{"AutoShadowBusyAfterSettledRecoveryKeepsLease", func(h scenario) { autoShadowBusyAfterRecoveryKeepsLease(h, true) }},
		{"AutoShadowConflictCanStageAlongsideOlderTable", func(h scenario) { autoShadowConflictWithTable(h, 1, "older") }},
		{"AutoShadowConflictCannotEvictTable", func(h scenario) { autoShadowConflictWithTable(h, 4, "older") }},
		{"AutoShadowConflictCannotClaimNewerTable", func(h scenario) { autoShadowConflictWithTable(h, 1, "newer") }},
		{"AutoShadowConflictCannotClaimRecreatedTable", func(h scenario) { autoShadowConflictWithTable(h, 1, "recreated") }},
		{"AutoShadowNoneSwitchesToTable", autoShadowNoneSwitchesToTable},
		{"AutoConflictKeepsOlderTableRoute", func(h scenario) { autoConflictKeepsUnmarkedTableRoute(h, true) }},
		{"AutoConflictKeepsNewerTableRoute", func(h scenario) { autoConflictKeepsUnmarkedTableRoute(h, false) }},
		{"AutoFirstLeasePassthrough", autoFirstLeasePassthrough},
		{"AutoDeferredVote", autoDeferredVote},
		{"AutoRecoveryToAutoAsk", autoRecoveryToAutoAsk},
		{"AutoNonePassthrough", autoNonePassthrough},
		{"AutoTableNoneStartsFresh", autoTableNoneStartsFresh},
		{"AutoTableNoneToContinuation", autoTableNoneToContinuation},
		{"AutoTableNoneToExactRetry", autoTableNoneToExactRetry},
		{"AutoTableNoneToOverride", autoTableNoneToOverride},
		{"AutoTableNoneToFailedReview", autoTableNoneToFailedReview},
		{"AutoBusyEligibleAskSetsHistory", autoBusyEligibleAskSetsHistory},
		{"AutoBusyAskCountsHistoryAndDwell", autoBusyAskCountsHistoryAndDwell},
		{"AutoShadowRecoveryRetainsHistory", autoShadowRecoveryRetainsHistory},
		{"AutoBusyAfterRecovery", autoBusyAfterRecovery},
		{"AutoRecoveryObservesBehindProposal", autoRecoveryObservesBehindProposal},
		{"AutoUnconfirmedEngineSwitch", autoUnconfirmedEngineSwitch},
		{"AutoContinuationUsesPreStageRun", autoContinuationRun},
		{"AutoRebuiltPinStagesFallback", autoRebuiltPinFallback},
		{"AutoShadowDoesNotSettleTemporaryPin", autoShadowTemporary},
		{"AutoRestageClearsOldRouteAcknowledgement", autoRestageAcknowledgement},
		{"AutoDemandAndObservationOrdering", autoDemandOrdering},
		{"AutoChangeFenceAndFallbackReentry", autoChangeFenceAndFallback},
		{"AutoEscalationHoldAndHeadroom", autoEscalation},
		{"AutoRetryConfirmsEscalation", func(h scenario) { autoRetryConfirm(h, false) }},
		{"AutoRetryConfirmsReentry", func(h scenario) { autoRetryConfirm(h, true) }},
		{"AutoTemporaryPinsAndKeywords", autoTemporary},
		{"AutoKeywordSupersedesReview", autoKeywordSupersedesReview},
		{"AutoActivityAndLateReview", autoActivityAndReview},
		{"AutoReviewSnapshotLifecycle", autoReviewSnapshotLifecycle},
		{"AutoLateAskKeepsOriginatingClockAndCap", autoLateAsk},
		{"AutoConflictReplayPreservesDecisionSequence", autoConflictReplay},
		{"AutoTemporaryObservationsFenceOlderAutomaticSuccess", autoTemporaryObservations},
		{"AutoConcurrentCommitSettle", autoConcurrentCommitSettle},
		{"AutoExplicitPinBeatsKeyword", autoExplicitPinBeatsKeyword},
		{"AutoConflictUsesConfirmedTempPin", autoConflictUsesConfirmedTempPin},
		{"AutoTemporaryPassthroughNeedsEligibility", autoTemporaryPassthroughNeedsEligibility},
		{"AutoServingEngineSwitchFencesPendingWork", autoEngineSwitch},
		{"AutoOldTablePendingAndRatingAreFenced", autoOldTablePendingIsFenced},
		{"AutoOldAutoPendingAndRatingAreFenced", autoOldAutoPendingIsFenced},
		{"AutoVotesUseOriginatingCapsInEitherSettlementOrder", func(h scenario) { checkVoteCaps(h, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := time.Now()
			scope, _ := state.ScopeHash("tenant", "group", "principal", "session", "")
			tc.test(scenario{t, newStore(t, func() time.Time { return clock }), scope})
		})
	}
}

type scenario struct {
	t *testing.T
	s state.Store
	k [32]byte
}

const (
	ttl   = time.Hour
	small = "route-small"
	large = "route-large"
)

func id(n int) string        { return fmt.Sprintf("018bcfe5-6800-7000-8000-%012d", n) }
func digest(n uint64) string { return fmt.Sprintf("%064x", n) }

func (h scenario) check(ok bool, msg string, args ...any) {
	h.t.Helper()
	if !ok {
		h.t.Fatalf(msg, args...)
	}
}

func (h scenario) begin(n int, count uint64, edit func(*state.BeginInput)) state.BeginResult {
	h.t.Helper()
	in := state.BeginInput{
		AttemptID: id(n), Lineage: contract.Lineage{C: count, H: digest(count)},
		PrefixHash: func(count int) (string, bool) {
			if count < 0 {
				return "", false
			}
			return digest(uint64(count)), true
		},
		Engine: contract.RolloutTable, ScopeTTL: ttl, PendingTTL: ttl, LeaseTTL: ttl,
		AliasDefault: route(small, "low"),
	}
	if edit != nil {
		edit(&in)
	}
	got, err := h.s.Begin(h.t.Context(), h.k, in)
	h.check(err == nil, "begin: %v", err)
	return got
}

func (h scenario) commit(n int, b state.BeginResult, edit func(*state.CommitInput)) state.CommitResult {
	h.t.Helper()
	in := state.CommitInput{AttemptID: id(n), Ver: b.Ver, Point: b.Reason, Pending: route(small, "low"), ScopeTTL: ttl, PendingTTL: ttl}
	if edit != nil {
		edit(&in)
	}
	got, err := h.s.Commit(h.t.Context(), h.k, in)
	h.check(err == nil, "commit: %v", err)
	return got
}

func (h scenario) settle(n int, kind contract.OutcomeKind, edit func(*state.SettleInput)) bool {
	h.t.Helper()
	in := state.SettleInput{AttemptID: id(n), Kind: kind, ScopeTTL: ttl, Served: &state.ServedRoute{Model: small, Domain: "synthetic", Provider: "synthetic", CacheIdentity: small, Known: true}}
	if edit != nil {
		edit(&in)
	}
	got, err := h.s.Settle(h.t.Context(), h.k, in)
	h.check(err == nil, "settle: %v", err)
	return got.Applied
}

func (h scenario) rate(n int, r *contract.Rate, v *contract.VoteAdd) bool {
	h.t.Helper()
	got, err := h.s.Rate(h.t.Context(), h.k, state.RateInput{AttemptID: id(n), Rating: r, Vote: v, ScopeTTL: ttl})
	h.check(err == nil, "rate: %v", err)
	return got.Stale
}

func (h scenario) read() state.Record {
	h.t.Helper()
	r, ok, err := h.s.Read(h.t.Context(), h.k)
	h.check(ok && err == nil, "read: found=%t, err=%v", ok, err)
	return r
}

func ask(in *state.BeginInput) { in.NewAsk = true }
func reviewEvery(k uint64) func(*state.BeginInput) {
	return func(in *state.BeginInput) { in.Continuation, in.ReviewEveryRequests = true, k }
}

func route(m, effort string) contract.Pending {
	return contract.Pending{M: m, E: contract.StateEffort(effort), D: "synthetic", Tier: new(contract.TierLow)}
}

func advice(n, k uint64, clock *uint64) *contract.Rate {
	r := &contract.Rate{N: n, Tier: contract.TierLow, Act: contract.ActivityCode, Conf: 1, P: contract.TierProbabilities{Low: 1}, T: clock, K: k}
	if clock == nil {
		r.Obs = new(n)
	}
	return r
}

func vote(n, k uint64, tier contract.Tier) *contract.VoteAdd {
	return &contract.VoteAdd{N: n, K: k, Add: tier}
}

func lineageRows(h scenario) {
	first := h.begin(1, 3, func(i *state.BeginInput) { i.Child = true })
	h.check(first.Reason == contract.ReasonNewAsk && first.AcquiredLease && first.Seq == 1 && first.Record.Vote.M == 0, "first child does not spawn: %+v", first)
	h.commit(1, first, func(i *state.CommitInput) { i.Pending = route(large, "high") })
	retry := h.begin(2, 3, ask)
	h.check(retry.Reason == contract.ReasonPinned && retry.Pending != nil && retry.Pending.M == large && !retry.AcquiredLease, "retry: %+v", retry)
	h.settle(2, contract.OutcomeSuccess, func(i *state.SettleInput) {
		i.Served.Model = large
		i.Usage = &contract.Usage{Input: 1, Output: 9}
	})
	appendOnly := h.begin(3, 5, reviewEvery(0))
	h.check(appendOnly.Record.Pin != nil && appendOnly.Record.Pin.M == large, "append-only lost the pin")
	reset := h.begin(4, 1, reviewEvery(1))
	r := reset.Record
	h.check(reset.Reason == contract.ReasonLineageReset && reset.AcquiredLease && r.Pin == nil && len(r.Pend) == 0, "rewind did not reset: %+v", reset)
	h.check(r.Vote.From == 1 && r.Vote.M == 0 && r.Vote.Route.Model == large && r.Vote.ResetN == 3 && r.Cache[small].Out == 9, "reset lost observations or kept lineage policy state: %+v", r)
	h.check(!h.settle(3, contract.OutcomeSuccess, nil), "pre-reset outcome accepted")
}

func outcomes(h scenario) {
	a := h.begin(1, 1, ask)
	h.commit(1, a, func(i *state.CommitInput) {
		i.Pending.R = advice(1, 2, new(uint64(1)))
		i.Pending.V = vote(1, 2, contract.TierLow)
	})
	h.begin(2, 3, reviewEvery(0))
	h.check(h.settle(2, contract.OutcomeSuccess, nil), "newer reply not settled")
	newer := h.read()
	h.check(h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 1}; i.OutputFingerprint = new(digest(1)) }), "older measured reply not settled")
	r := h.read()
	h.check(reflect.DeepEqual(r.Pin, newer.Pin) && r.Vote.Dwell == 0 && len(r.Prov) == 0 && len(r.Cache) == 0, "older success changed physical observations")
	h.check(r.Rate.N == 1 && r.Vote.M == 1 && len(r.Vote.L) == 1, "pinned 2 suppressed rating/vote/measured history from 1")
	h.check(!h.settle(1, contract.OutcomeSuccess, nil) && !h.settle(99, contract.OutcomeSuccess, nil), "duplicate or unknown reply applied")
	lost := h.begin(3, 5, reviewEvery(0))
	h.check(lost.Record.Pin.Seq == 2 && lost.Record.Vote.M == 1, "no outcome should mean no new pin")
}

func conflict(h scenario) {
	open := h.begin(1, 1, ask)
	h.commit(1, open, func(i *state.CommitInput) { i.KeepLease = true })
	h.settle(1, contract.OutcomeSuccess, nil)
	h.rate(1, advice(1, 3, new(uint64(1))), nil)
	loser := h.begin(2, 3, reviewEvery(1))
	h.check(loser.Reason == contract.ReasonLateRating, "wanted late rating")
	winner := h.begin(3, 3, nil)
	h.check(winner.Pending != nil, "retry must stage the winning route")
	before := h.read()
	got := h.commit(2, loser, func(i *state.CommitInput) {
		i.Escalation = &state.Escalation{Failure: contract.FailureSeen{Signature: "a1"}, Consumed: true, Hold: 9}
	})
	after := h.read()
	h.check(got.Conflict && *before.Ver == *after.Ver && bool(after.Rate.Due) && after.Fail == nil && after.Vote.T == 1, "loser wrote a decision")
	retry := h.begin(2, 3, func(i *state.BeginInput) { i.ConflictRetry = true; i.NewAsk = true })
	h.check(retry.Mode == state.ModePinned && retry.Reason == contract.ReasonConflictReused && !retry.AcquiredLease && retry.Pending != nil && retry.Pending.M == winner.Pending.M, "retry did not reuse route: %+v", retry)
	h.check(h.settle(2, contract.OutcomeSuccess, nil) && h.read().Pin.Seq == retry.Seq, "conflict retry not settleable")
}

func lateRate(h scenario) {
	for _, before := range []bool{true, false} {
		n := 1
		if !before {
			n = 2
		}
		b := h.begin(n, uint64(n), ask)
		h.commit(n, b, func(i *state.CommitInput) { i.KeepLease = true })
		if !before {
			h.settle(n, contract.OutcomeSuccess, nil)
		}
		r := advice(b.Seq, 3, new(uint64(n)))
		r.P = contract.TierProbabilities{Low: .7, Medium: .3}
		r.Cont = new(contract.Probability(.4))
		h.check(!h.rate(n, r, vote(b.Seq, 3, contract.TierLow)), "late rating went stale")
		if before {
			mid := h.read()
			h.check(mid.Rate == nil && bool(mid.Pend[id(n)].R.Due), "rating was not staged before success")
			h.settle(n, contract.OutcomeSuccess, nil)
		}
		after := h.read()
		h.check(after.Rate.N == b.Seq && bool(after.Rate.Due) && after.Rate.P.Medium == .3 && *after.Rate.Cont == .4 && len(after.Vote.L) == n && after.Lease == nil, "late rating did not become durable")
	}
	b := h.begin(3, 3, reviewEvery(1))
	h.check(b.Reason == contract.ReasonLateRating && !b.AcquiredLease, "ready rating lost to review")
	h.commit(3, b, func(i *state.CommitInput) { i.Pending.V = vote(2, 3, contract.TierLow) })
	h.settle(3, contract.OutcomeApplyRejected, nil)
	r := h.read()
	h.check(r.Rate != nil && !bool(r.Rate.Due) && r.Vote.T == 2 && len(r.Vote.L) == 2, "late ask ticked or voted twice or rejection deleted rating")
}

func staleRates(h scenario) {
	start := func(n int, count uint64) state.BeginResult {
		b := h.begin(n, count, ask)
		h.commit(n, b, func(i *state.CommitInput) { i.KeepLease = true })
		return b
	}
	start(1, 1)
	h.settle(1, contract.OutcomeApplyRejected, nil)
	h.check(h.rate(1, advice(1, 2, new(uint64(1))), nil), "rejected callback accepted")
	b := start(2, 3)
	h.settle(2, contract.OutcomeFailure, nil)
	h.check(!h.rate(2, advice(b.Seq, 2, new(uint64(2))), nil) && h.read().Rate == nil, "failed request applied late advice without success")
	b = start(3, 5)
	for n := 4; n <= 7; n++ {
		h.begin(n, uint64(n+2), nil)
	}
	h.check(h.rate(3, advice(b.Seq, 2, new(uint64(3))), nil), "evicted callback accepted")
	loser := h.begin(8, 10, ask)
	h.begin(9, 11, ask)
	h.check(h.rate(9, nil, nil) && h.read().Lease.A == id(8), "other attempt released lease")
	h.check(h.commit(8, loser, nil).Conflict && h.rate(8, nil, nil), "losing commit did not fence callback")
	start(10, 12)
	reset := h.begin(11, 1, ask)
	h.check(reset.Record.Lease.A == id(11) && h.rate(10, advice(10, 2, new(uint64(1))), nil), "reset did not fence callback")
	h.check(!h.rate(11, nil, nil) && h.read().Lease == nil, "failed classifier call did not release its lease")
}

func reviewClock(h scenario) {
	for n := 1; n <= 5; n++ {
		b := h.begin(n, uint64(n), ask) // #nosec G115 -- The scenario uses the positive ordinals 1 through 5.
		h.commit(n, b, func(i *state.CommitInput) {
			if n == 5 {
				i.Escalation = &state.Escalation{Failure: contract.FailureSeen{Signature: "a1"}, Consumed: true, Hold: 7}
			}
		})
	}
	b := h.begin(6, 6, reviewEvery(1))
	h.commit(6, b, nil)
	h.check(h.read().Vote.T == 5, "review launch advanced clock")
	h.rate(6, nil, nil)
	h.check(h.read().Vote.T == 5, "failed review advanced clock")
	b = h.begin(7, 7, reviewEvery(1))
	h.commit(7, b, nil)
	h.rate(7, advice(b.Seq, 2, nil), vote(b.Seq, 2, contract.TierLow))
	h.settle(7, contract.OutcomeSuccess, nil)
	h.check(len(h.read().Vote.L) == 0, "review answer voted on arrival")
	b = h.begin(8, 8, reviewEvery(1))
	h.commit(8, b, func(i *state.CommitInput) { i.Pending.V = vote(b.Seq, 2, contract.TierLow) })
	h.settle(8, contract.OutcomeSuccess, nil)
	h.check(h.read().Vote.T == 6 && len(h.read().Vote.L) == 0, "review consumption did not respect held tick")
	b = h.begin(9, 9, ask)
	h.commit(9, b, func(i *state.CommitInput) { i.Pending.V = vote(b.Seq, 2, contract.TierLow); i.KeepLease = true })
	h.settle(9, contract.OutcomeSuccess, nil)
	h.rate(9, advice(9, 2, new(uint64(7))), vote(9, 2, contract.TierLow))
	r := h.read()
	h.check(r.Vote.T == 7 && len(r.Vote.L) == 0, "hold endpoint was not inclusive")
	b = h.begin(10, 10, reviewEvery(0))
	h.commit(10, b, nil)
	h.check(h.read().Vote.T == 7, "timed-out new ask's answer counted twice")
}

func deferredReview(h scenario) {
	for n := 1; n < 12; n++ {
		h.begin(n, uint64(n), nil)
	}
	b := h.begin(12, 12, reviewEvery(2))
	h.check(b.Reason == contract.ReasonReview, "12 was not review")
	h.commit(12, b, nil)
	h.begin(13, 13, reviewEvery(2))
	h.rate(12, advice(12, 3, nil), nil)
	h.settle(12, contract.OutcomeSuccess, nil)
	b = h.begin(14, 14, reviewEvery(2))
	h.check(b.Reason == contract.ReasonLateRating && *b.Record.RD == 1, "14 did not defer review")
	h.commit(14, b, func(i *state.CommitInput) { i.Pending.V = vote(14, 1, contract.TierLow) })
	h.settle(14, contract.OutcomeSuccess, nil)
	r := h.read()
	h.check(r.Vote.T == 1 && slices.Equal(r.Vote.L, []contract.VoteEntry{{N: 12, K: 3, Tier: contract.TierLow}}), "review did not vote once at consumption with originating cap: %+v", r.Vote)
	b = h.begin(15, 15, reviewEvery(2))
	h.check(b.Reason == contract.ReasonReview, "deferred review did not launch at 15")
	h.commit(15, b, nil)
	h.check(*h.read().RD == 0, "launch did not clear deferral")
}

func alternatingReview(h scenario) {
	for n := 1; n <= 6; n++ {
		b := h.begin(n, uint64(n), reviewEvery(1))
		want := contract.ReasonReview
		if n%2 == 0 {
			want = contract.ReasonLateRating
		}
		h.check(b.Reason == want, "%d got %s, want %s", n, b.Reason, want)
		h.commit(n, b, nil)
		if n%2 != 0 {
			h.rate(n, advice(b.Seq, 2, nil), nil)
		}
		h.settle(n, contract.OutcomeSuccess, nil)
	}
}

func escalation(h scenario) {
	b := h.begin(1, 1, ask)
	h.commit(1, b, func(i *state.CommitInput) { i.Pending.V = vote(1, 2, contract.TierLow) })
	h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 1} })
	for n := 2; n < 9; n++ {
		h.begin(n, uint64(n), nil)
	}
	b = h.begin(9, 9, ask)
	h.commit(9, b, func(i *state.CommitInput) { i.Pending.V = vote(9, 2, contract.TierHigh) })
	b = h.begin(10, 10, func(i *state.BeginInput) {
		i.Continuation = true
		i.RepeatedFailure = &contract.FailureSeen{Signature: "a1"}
	})
	h.check(b.Reason == contract.ReasonEscalation && !b.AcquiredLease, "table repeat did not preempt classifier")
	h.commit(10, b, func(i *state.CommitInput) {
		i.Escalation = &state.Escalation{Failure: contract.FailureSeen{Signature: "a1"}, Consumed: true, Hold: 5}
	})
	r := h.read()
	h.check(r.Pin.M == small && r.Vote.ResetN == 10 && len(r.Vote.L) == 0 && r.Vote.M == 1 && r.Fail.Hold == 5, "escalation didn't reset while keeping incumbent and measured history")
	b = h.begin(11, 11, ask)
	h.commit(11, b, func(i *state.CommitInput) { i.Pending.V = vote(11, 2, contract.TierHigh) })
	h.settle(10, contract.OutcomeFailure, nil)
	h.settle(11, contract.OutcomeSuccess, nil)
	h.settle(9, contract.OutcomeSuccess, nil)
	h.begin(12, 12, nil)
	r = h.read()
	h.check(len(r.Vote.L) == 0 && len(r.Pend) > 0 && r.Vote.T == 4 && r.Fail.Hold == 5, "hold/reset fence or pinned clock broken")
}

func seenFailure(h scenario) {
	open := h.begin(1, 1, ask)
	h.commit(1, open, func(i *state.CommitInput) { i.KeepLease = true })
	h.settle(1, contract.OutcomeSuccess, nil)
	h.rate(1, advice(1, 2, new(uint64(1))), nil)
	repeat := func(sig string, index uint64) func(*state.BeginInput) {
		return func(i *state.BeginInput) {
			i.Continuation = true
			i.RepeatedFailure = &contract.FailureSeen{Signature: sig, Index: &index}
		}
	}
	eval := func(n int, b state.BeginResult, sig string, consume bool) {
		h.commit(n, b, func(i *state.CommitInput) {
			i.Escalation = &state.Escalation{Failure: contract.FailureSeen{Signature: sig}, Consumed: consume, Hold: 4}
		})
	}
	b := h.begin(2, 2, repeat("a1", 1))
	h.check(b.Reason == contract.ReasonEscalation, "repeat did not preempt a ready answer")
	eval(2, b, "a1", false)
	r := h.read()
	h.check(bool(r.Rate.Due) && r.Fail.Seen.Signature == "a1" && r.Vote.T == 1 && r.Fail.Hold == 0, "unconsumed escalation mutated advice/clock/hold")
	b = h.begin(3, 3, repeat("a1", 2))
	h.check(b.Reason == contract.ReasonLateRating, "table compared occurrence index or blocked ready rating")
	h.commit(3, b, nil)
	b = h.begin(4, 4, repeat("a1", 3))
	h.check(b.Reason == contract.ReasonPinned, "unconsumed signature fired again")
	b = h.begin(5, 5, repeat("b2", 4))
	eval(5, b, "b2", true)
	b = h.begin(6, 6, repeat("a1", 5))
	h.check(b.Reason == contract.ReasonEscalation, "consumed B did not clear seen A")
	b = h.begin(7, 7, ask)
	eval(7, b, "c3", false)
	b = h.begin(8, 8, repeat("c3", 6))
	h.check(b.Reason == contract.ReasonPinned && b.Record.Vote.T == 3, "new ask did not tick or remember its unconsumed repeat")
}

func voteCaps(h scenario) { checkVoteCaps(h, false) }

func checkVoteCaps(h scenario, auto bool) {
	for _, tc := range []struct {
		a, b  uint64
		order [2]int
		want  []uint64
	}{
		{1, 3, [2]int{10, 11}, []uint64{10, 11}}, {1, 3, [2]int{11, 10}, []uint64{10, 11}},
		{3, 1, [2]int{10, 11}, []uint64{11}}, {3, 1, [2]int{11, 10}, []uint64{11}},
	} {
		h.k, _ = state.ScopeHash("tenant", "group", "principal", fmt.Sprint(tc), "")
		begin, commit := h.begin, h.commit
		if auto {
			begin, commit = h.autoBegin, h.autoCommit
		}
		for n := 1; n < 10; n++ {
			begin(n, uint64(n), nil)
		}
		for n, k := range []uint64{tc.a, tc.b} {
			id := n + 10
			b := begin(id, uint64(id), ask)
			commit(id, b, func(i *state.CommitInput) {
				i.Pending.R, i.Pending.V = advice(b.Seq, k, new(uint64(n+1))), vote(b.Seq, k, contract.TierLow) // #nosec G115 -- n is the index in a two-element array.
				i.Pending.M = large
			})
		}
		for _, n := range tc.order {
			h.settle(n, contract.OutcomeSuccess, nil)
		}
		r := h.read()
		got := make([]uint64, 0, len(r.Vote.L))
		for _, v := range r.Vote.L {
			got = append(got, v.N)
		}
		h.check(slices.Equal(got, tc.want) && r.Rate.N == 11, "caps %d/%d, order %v: got %v; want %v", tc.a, tc.b, tc.order, got, tc.want)
		b := begin(12, 12, ask)
		commit(12, b, func(i *state.CommitInput) { i.Pending.V = vote(11, tc.b, contract.TierHigh) })
		h.settle(12, contract.OutcomeSuccess, nil)
		after := h.read().Vote.L
		h.check(slices.Equal(after, r.Vote.L), "reapplying vote 11 changed the list: got %v, want %v", after, r.Vote.L)
	}
}

func noVote(h scenario) {
	seed := h.begin(1, 1, ask)
	h.commit(1, seed, func(i *state.CommitInput) {
		i.Pending.R = advice(seed.Seq, 2, new(uint64(1)))
		i.Pending.V = vote(seed.Seq, 2, contract.TierLow)
	})
	h.settle(1, contract.OutcomeSuccess, nil)
	before := h.read()
	h.check(slices.Equal(before.Vote.L, []contract.VoteEntry{{Tier: contract.TierLow, N: 1, K: 2}}), "same-tier advice did not seed a vote")
	for n, reason := range []contract.Reason{contract.ReasonKeyword, contract.ReasonPinModel, contract.ReasonHold, contract.ReasonClassifierUnavailable, contract.ReasonNewAsk} {
		n += 2
		b := h.begin(n, uint64(n), ask)
		h.commit(n, b, func(i *state.CommitInput) {
			switch reason {
			case contract.ReasonKeyword, contract.ReasonPinModel, contract.ReasonHold:
				i.SuppressPolicy = true
				i.Pending.V = vote(b.Seq, 2, contract.TierHigh)
				i.Escalation = &state.Escalation{Failure: contract.FailureSeen{Signature: "a1"}, Consumed: true, Hold: 9}
			case contract.ReasonNewAsk:
				i.Pending.R = advice(b.Seq, 2, new(b.Seq))
				i.Pending.R.Tier, i.Pending.R.P = contract.TierUncertain, contract.TierProbabilities{Uncertain: 1}
				i.Pending.V = vote(b.Seq, 2, contract.TierUncertain)
			}
		})
		h.settle(n, contract.OutcomeSuccess, nil)
		r := h.read()
		h.check(r.Vote.T == before.Vote.T+1 && slices.Equal(r.Vote.L, before.Vote.L) &&
			r.Vote.ResetN == before.Vote.ResetN && reflect.DeepEqual(r.Fail, before.Fail),
			"%s did not tick once or changed votes/escalation: vote=%+v fail=%+v", reason, r.Vote, r.Fail)
		before = r
	}
}

func dwell(h scenario) {
	for n, tc := range []struct {
		served, effort string
		from, dwell    uint64
	}{
		{large, "low", 1, 0}, {large, "low", 1, 1}, {large, "high", 3, 0}, {small, "high", 4, 0},
	} {
		n++
		b := h.begin(n, uint64(n), ask)
		h.commit(n, b, func(i *state.CommitInput) {
			i.Pending = route(small, tc.effort)
			i.Pending.FB = &contract.PendingFallback{M: large, E: contract.StateEffort(tc.effort), Tier: new(contract.TierHigh)}
		})
		h.settle(n, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = tc.served })
		r := h.read()
		wantTier := contract.TierLow
		if tc.served == large {
			wantTier = contract.TierHigh
		}
		h.check(r.Pin.M == tc.served && string(r.Pin.E) == tc.effort && *r.Pin.Tier == wantTier && r.Vote.From == tc.from && r.Vote.Dwell == tc.dwell, "served pair did not drive pin and dwell: %+v %+v", r.Pin, r.Vote)
	}
}

func effortReplayRejectionFence(h scenario) {
	stage := func(n, before int, effort contract.Effort) {
		b := h.begin(n, uint64(before), ask) // #nosec G115 -- test offsets are positive.
		c := h.commit(n, b, func(in *state.CommitInput) {
			in.EffortChange = &contract.EffortChange{
				Message: contract.EffortMessage{Before: before, Effort: effort},
				Attempt: id(n), Anchor: digest(1),
			}
			in.EffortTurn = &before
		})
		h.check(!c.Conflict, "control stage lost its CAS")
	}
	stage(1, 1, contract.EffortLow)
	stage(2, 3, contract.EffortHigh)
	h.check(h.settle(1, contract.OutcomeApplyRejected, nil), "older apply rejection did not settle")
	r := h.read()
	h.check(len(r.EffortChanges) == 2 && r.EffortTurn == 3, "older rejection changed the replay already staged for a newer turn")
	h.check(h.settle(2, contract.OutcomeApplyRejected, nil), "latest apply rejection did not settle")
	r = h.read()
	h.check(len(r.EffortChanges) == 1 && r.EffortChanges[0].Message.Effort == contract.EffortLow && r.EffortTurn == 1,
		"latest rejection did not discard just its staged control and restore the previous active turn")
	b := h.begin(3, 5, ask)
	c := h.commit(3, b, func(in *state.CommitInput) { in.EffortTurn = new(1) })
	h.check(!c.Conflict, "replay-only stage lost its CAS")
	h.check(h.settle(3, contract.OutcomeApplyRejected, nil), "replay-only rejection did not settle")
	r = h.read()
	h.check(len(r.EffortChanges) == 1 && r.EffortTurn == 1, "replay-only rejection cleared the active turn")
	b = h.begin(4, 7, ask)
	c = h.commit(4, b, func(in *state.CommitInput) { in.EffortTurn = new(7) })
	h.check(!c.Conflict && h.read().EffortTurn == 7, "same-effort ask did not advance its active turn")
	h.check(h.settle(4, contract.OutcomeApplyRejected, nil), "same-effort ask rejection did not settle")
	r = h.read()
	h.check(len(r.EffortChanges) == 1 && r.EffortTurn == 1, "same-effort ask rejection did not restore the prior turn")
}

func limits(h scenario) {
	for n := 1; n <= 5; n++ {
		h.begin(n, uint64(n), nil)
	}
	r := h.read()
	_, evicted := r.Pend[id(1)]
	h.check(len(r.Pend) == 4 && !evicted, "oldest pending entry not evicted")
	for n := 6; n <= 38; n++ {
		count := uint64(n) // #nosec G115 -- n is between 6 and 38.
		h.begin(n, count, nil)
		h.settle(n, contract.OutcomeSuccess, func(i *state.SettleInput) {
			i.Served.CacheIdentity = fmt.Sprintf("%02d", n)
			i.Usage = &contract.Usage{Input: 1, CacheRead: 2, Output: 3}
			i.OutputFingerprint = new(digest(count))
		})
	}
	r = h.read()
	h.check(len(r.Prov) == 32 && r.Prov[0].Ordinal == 7 && r.Prov[31].Ordinal == 38, "wrong provenance window")
	h.check(len(r.Cache) == 4 && r.Cache["38"].Out == 3 && r.Cache["35"].Reads == 2, "wrong cache window: %v", r.Cache)
}

func provisionalPin(h scenario) {
	h.begin(1, 1, nil)
	h.check(h.settle(1, contract.OutcomeSuccess, nil), "initial pin not settled")
	first := h.begin(2, 3, ask)
	h.check(!h.commit(2, first, func(in *state.CommitInput) { in.Pending = route(small, "low") }).Conflict, "first pending not committed")
	latest := h.begin(3, 3, nil)
	h.check(!h.commit(3, latest, func(in *state.CommitInput) {
		in.Restage = true
		in.Pending = route(large, "high")
		in.Pending.D = "new-domain"
	}).Conflict, "newest pending not restaged")
	next := h.begin(4, 5, func(in *state.BeginInput) { in.Continuation = true })
	h.check(next.Reason == contract.ReasonPinned && next.ProvisionalPin != nil && next.ProvisionalPin.M == large &&
		next.ProvisionalPin.D == "new-domain" && next.Record.Run != nil && next.Record.Run.O == 3 && next.ProvisionalPin.Seq == latest.Seq,
		"continuation did not follow newest preceding attempt: %+v", next)
	persisted := h.read()
	h.check(persisted.Pin != nil && persisted.Pin.M == small && persisted.Pin.Seq == 1 && persisted.Pend[id(4)].M == large,
		"continuation changed the settled pin or staged the wrong route: %+v", persisted)
}

func domainBoundary(h scenario) {
	for i, tc := range []struct {
		count  uint64
		domain string
		first  uint64
	}{
		{1, "domain-a", 1}, {3, "domain-a", 1}, {5, "domain-b", 5}, {7, "domain-b", 5},
	} {
		begun := h.begin(i+1, tc.count, ask)
		m, e := small, "low"
		if i%2 == 1 {
			m, e = large, "high"
		}
		committed := h.commit(i+1, begun, func(in *state.CommitInput) {
			in.Pending.M, in.Pending.E, in.Pending.D = m, contract.StateEffort(e), tc.domain
		})
		h.check(!committed.Conflict && committed.Run != nil && committed.Run.D == tc.domain && committed.Run.O == tc.first, "staged run: %+v", committed)
		r := h.read()
		h.check(r.Run != nil && r.Run.D == tc.domain && r.Run.O == tc.first && r.Run.M == m && string(r.Run.E) == e, "stored run: %+v", r.Run)
		h.check(h.settle(i+1, contract.OutcomeSuccess, func(in *state.SettleInput) {
			in.Served.Domain = tc.domain
			in.OutputFingerprint = new(digest(tc.count))
		}), "settlement %d", i)
		r = h.read()
		p := r.Prov[len(r.Prov)-1]
		h.check(p.Ordinal == tc.count && p.Domain == tc.domain && r.Run.O == tc.first, "provenance/run: %+v %+v", p, r.Run)
	}
}

func isolation(h scenario) {
	h.begin(1, 1, ask)
	for _, tc := range [][3]string{{"another", "group", "principal"}, {"tenant", "other", "principal"}, {"tenant", "group", "other"}} {
		key, _ := state.ScopeHash(tc[0], tc[1], tc[2], "session", "")
		_, found, err := h.s.Read(h.t.Context(), key)
		h.check(err == nil && !found, "cross-caller read for %v: found=%t, err=%v", tc, found, err)
	}
	m, a, other := state.ModelHoldKey("tenant", "same"), state.AccountHoldKey("tenant", "same"), state.ModelHoldKey("other", "same")
	for _, key := range []string{m, a} {
		err := h.s.SetHold(h.t.Context(), key, ttl)
		h.check(err == nil, "set hold: %v", err)
	}
	got, err := h.s.Holds(h.t.Context(), []string{m, other, a})
	h.check(err == nil && len(got) == 2 && got[m] > 0 && got[a] > 0 && got[other] == 0, "holds not tenant/kind isolated: %v %v", got, err)
}

func claimEvent(h scenario) {
	key := state.EventKey("a", id(1), "deployment", "0")
	duplicate := state.EventKey("a", id(1), "deployment", "1")
	const workers = 8
	type result struct {
		first bool
		err   error
	}
	results := make(chan result, workers)
	for range workers {
		go func() { first, err := h.s.Claim(h.t.Context(), key, time.Minute); results <- result{first, err} }()
	}
	winners := 0
	for range workers {
		r := <-results
		h.check(r.err == nil, "claim: %v", r.err)
		if r.first {
			winners++
		}
	}
	h.check(winners == 1, "claim winners = %d, want 1", winners)
	first, err := h.s.Claim(h.t.Context(), duplicate, time.Minute)
	h.check(first && err == nil, "fallback claim = %v, %v", first, err)
}

func restagePinnedRoute(h scenario) {
	b := h.begin(1, 1, ask)
	h.commit(1, b, func(c *state.CommitInput) { c.KeepLease = true })
	if !h.settle(1, contract.OutcomeSuccess, nil) {
		h.t.Fatal("missing initial route")
	}
	r := &contract.Rate{N: 1, Tier: contract.TierLow, Act: contract.ActivityDocs, Conf: 1, P: contract.TierProbabilities{Low: 1}, K: 2, T: new(uint64(1))}
	h.check(!h.rate(1, r, nil), "late rating stale")
	b = h.begin(2, 1, nil)
	want := b.Record
	update := func(c *state.CommitInput) {
		c.Restage = true
		c.Pending = route(large, "high")
		c.Pending.FB = &contract.PendingFallback{M: small, E: "high", Tier: new(contract.TierLow)}
	}
	h.check(!h.commit(2, b, update).Conflict, "restage conflicted")
	got := h.read()
	p := got.Pend[id(2)]
	h.check(p.M == large && p.E == "high" && p.FB != nil && p.FB.M == small && p.Seq == b.Seq, "restage pending: %+v", p)
	h.check(reflect.DeepEqual(want.Vote, got.Vote) && reflect.DeepEqual(want.Rate, got.Rate) && reflect.DeepEqual(want.Lease, got.Lease) && reflect.DeepEqual(want.Fail, got.Fail), "restage modified policy state")
	h.check(h.commit(2, b, update).Conflict, "stale restage succeeded")
}

func resetRetryTurn(h scenario, engine contract.RolloutEngine) {
	begin := func(n int, count uint64, edit func(*state.BeginInput)) state.BeginResult {
		return h.begin(n, count, func(i *state.BeginInput) {
			i.Engine = engine
			if edit != nil {
				edit(i)
			}
		})
	}
	begin(1, 4, ask)
	continued := func(i *state.BeginInput) { i.Continuation = true }
	first := begin(2, 3, continued)
	h.check(first.NewAsk && first.Record.Lin.NA && first.Reason == contract.ReasonLineageReset, "compaction did not promote continuation: %+v", first)
	if engine == contract.RolloutAuto {
		h.autoCommit(2, first, nil)
	} else {
		h.commit(2, first, nil)
	}
	h.settle(2, contract.OutcomeSuccess, nil)
	for _, n := range []int{3, 4} {
		retry := begin(n, 3, continued)
		h.check(retry.NewAsk && retry.Retry && !retry.AcquiredLease && retry.PrevRun == nil && retry.Record.Vote.T == 1,
			"retry lost effective new ask or changed the decision clock: %+v", retry)
	}
	next := begin(5, 4, continued)
	h.check(!next.NewAsk && !next.Retry && !next.Record.Lin.NA, "new continuation inherited the prior effective turn: %+v", next)
}
