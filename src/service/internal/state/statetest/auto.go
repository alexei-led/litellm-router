package statetest

import (
	"encoding/json"
	"reflect"
	"slices"
	"sync"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func (h scenario) autoBegin(n int, count uint64, edit func(*state.BeginInput)) state.BeginResult {
	h.t.Helper()
	return h.begin(n, count, func(in *state.BeginInput) {
		in.Engine = contract.RolloutAuto
		if edit != nil {
			edit(in)
		}
	})
}

func (h scenario) autoCommit(n int, b state.BeginResult, edit func(*state.CommitInput)) state.CommitResult {
	h.t.Helper()
	return h.commit(n, b, func(in *state.CommitInput) {
		in.Auto = &state.AutoCommitInput{BaselineDemand: 1, Retry: b.Retry}
		if edit != nil {
			edit(in)
		}
	})
}

func (h scenario) seedAuto() state.Record {
	h.t.Helper()
	b := h.autoBegin(1, 1, ask)
	h.autoCommit(1, b, func(i *state.CommitInput) { i.Auto.IncumbentCapability = new(1.5) })
	h.settle(1, contract.OutcomeSuccess, nil)
	return h.read()
}

func demand(n uint64, rank uint8) *contract.AutoPending {
	return &contract.AutoPending{N: &n, Demand: &rank, Headroom: new(false), DemandCause: new(contract.DemandClassifier)}
}

func proposal(mode contract.Mode, cat uint64, cause *contract.ChangeCause, accept *float64) *contract.AutoPending {
	return &contract.AutoPending{Accept: accept, Change: &contract.AutoPendingChange{Mode: mode, Cat: digest(cat), CC: cause}}
}

func autoProposalOwnership(h scenario) {
	selectAsk := func(n int, count uint64) {
		b := h.autoBegin(n, count, ask)
		h.autoCommit(n, b, func(i *state.CommitInput) {
			i.Pending.A = proposal(contract.ModeBalanced, 1, nil, new(2.0))
			i.Pending.V = vote(b.Seq, 2, contract.TierMedium)
		})
	}
	selectAsk(1, 1)
	before := h.read()
	continuation := h.autoBegin(2, 2, reviewEvery(0))
	h.check(continuation.CountDwell && continuation.Record.Vote.Dwell == 0, "begin published provisional dwell")
	h.commit(2, continuation, func(i *state.CommitInput) { i.Restage, i.CountDwell = true, continuation.CountDwell })
	h.check(continuation.ProvisionalPin != nil && reflect.DeepEqual(continuation.ProvisionalPin.Proposal, before.Pin.Proposal), "unsettled continuation lost the proposal for pricing")
	h.autoBegin(3, 2, reviewEvery(0)) // Exact retry.
	h.settle(2, contract.OutcomeFailure, nil)
	r := h.read()
	h.check(reflect.DeepEqual(before.Pin, r.Pin) && r.Pin.Proposal.N == 1 && r.Vote.Dwell == 1, "continuation or retry replaced the fence or counted twice")
	h.settle(1, contract.OutcomeFailure, nil)
	failed := h.read()
	h.check(failed.Pin == nil && failed.Pend[id(1)].Seq == 1 && reflect.DeepEqual(failed.Vote, r.Vote) && reflect.DeepEqual(failed.Auto, r.Auto), "failure did not invalidate only its own proposal")
	selectAsk(4, 3)
	h.settle(4, contract.OutcomeApplyRejected, nil)
	r = h.read()
	h.check(r.Pin == nil && r.Pend[id(4)].Seq == 0 && len(r.Vote.L) == 2 && r.Vote.M == 1, "rejection rolled back votes or kept the rejected proposal")
	selectAsk(5, 4)
	continuation = h.autoBegin(6, 5, reviewEvery(0))
	h.commit(6, continuation, func(i *state.CommitInput) { i.Restage, i.CountDwell = true, continuation.CountDwell })
	h.settle(6, contract.OutcomeSuccess, nil)
	h.settle(5, contract.OutcomeFailure, nil)
	r = h.read()
	h.check(r.Pin != nil && r.Pin.Seq == 6 && r.Pin.Proposal == nil && r.Vote.Dwell == 4, "continuation success did not confirm the pin exactly once")
}

func autoDeferredVote(h scenario) {
	b := h.autoBegin(1, 1, ask)
	h.autoCommit(1, b, func(i *state.CommitInput) {
		// A deferred effort retains demand evidence but cannot acknowledge it.
		i.Pending.A = demand(b.Seq, 3)
		i.Pending.V = vote(b.Seq, 2, contract.TierHigh)
		i.Pending.EffortBeta = true
	})
	r := h.read()
	h.check(r.Pin == nil && r.Auto.Mode.Value == nil && *r.Auto.Demand == 3 && *r.Auto.RoutedDemand == 1,
		"deferred effort acknowledged an unserved pair")
	h.check(r.Vote.M == 1 && len(r.Vote.L) == 1 && r.Vote.L[0].Tier == contract.TierHigh && r.Pend[id(1)].V == nil,
		"deferred effort lost the on-time vote")
}

func autoUnconfirmedEngineSwitch(h scenario) {
	b := h.autoBegin(1, 1, ask)
	h.autoCommit(1, b, func(i *state.CommitInput) { i.Pending.A = proposal(contract.ModeBalanced, 1, nil, nil) })
	r := h.read()
	h.check(r.Pin.Proposal != nil && r.Vote.M == 1, "missing Auto proposal")
	table := h.begin(2, 2, ask)
	h.check(table.Record.Pin == nil && table.Record.Vote.M == 0 && table.Record.Auto == nil, "Table inherited unconfirmed history")
	h.check(!h.settle(1, contract.OutcomeSuccess, nil) && h.read().Pin == nil, "old Auto success restored the unconfirmed pin")
}

// §7.3 engine switch: drop incompatible measured Table history on a genuine Auto ask.
func autoRecoveryToAutoAsk(h scenario) {
	stageTable := func(n int, count uint64) {
		b := h.begin(n, count, func(i *state.BeginInput) { i.Continuation, i.Lineage.Turn = true, "continuation" })
		if b.Mode == state.ModeDecide {
			h.commit(n, b, nil)
		}
	}
	stageTable(1, 2)
	stageTable(2, 3)
	measure := func(n int) {
		h.settle(n, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} })
	}
	measure(1)
	r := h.read()
	h.check(r.Lin.Recover && r.Vote.M == 1 && r.Auto == nil, "Table recovery must measure usage")
	b := h.autoBegin(3, 4, ask)
	h.check(b.AcquiredLease && b.Record.Auto != nil && b.Record.Vote.M == 0, "first Auto decision inherited measured Table history")
	measure(2)
	h.check(h.read().Vote.M == 1, "staged Table recovery stopped measuring after the engine changed")
}

func autoTableNoneStartsFresh(h scenario) {
	r := settleMeasuredTableNone(h)
	b := h.autoBegin(2, 2, ask)
	h.check(b.Record.Vote.M == 0 && reflect.DeepEqual(r.Pin, b.Record.Pin), "first Auto ask inherited measured Table history or lost its confirmed route")
}

func settleMeasuredTableNone(h scenario) state.Record {
	b := h.begin(1, 1, func(i *state.BeginInput) { i.Lineage.Turn, i.Continuation, i.AliasDefault.PT = "none", true, true })
	h.check(b.Pending != nil && b.Pending.PT && !b.OpeningRecovery, "wanted Table passthrough outside recovery")
	h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} })
	r := h.read()
	h.check(r.Vote.T == 0 && r.Vote.M == 1 && r.Vote.Route != nil, "wanted measured history without a decision tick")
	return r
}

func autoTableNoneToContinuation(h scenario) {
	prior := settleMeasuredTableNone(h)
	b := h.autoBegin(2, 2, reviewEvery(0))
	h.check(b.CountDwell && b.Pending != nil && !b.Pending.PT, "wanted eligible pinned continuation")
	h.commit(2, b, func(i *state.CommitInput) { i.Restage, i.CountDwell = true, b.CountDwell })
	h.check(h.read().Vote.Dwell == prior.Vote.Dwell+1, "selection did not count one continuation")
	h.settle(2, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} })
	r := h.read()
	h.check(r.Auto != nil && r.Vote.Dwell == prior.Vote.Dwell+1 && r.Vote.M == 0, "continuation learned again on success: %+v", r.Vote)
}

func autoTableNoneToExactRetry(h scenario) {
	prior := settleMeasuredTableNone(h)
	b := h.autoBegin(2, 1, func(i *state.BeginInput) { i.Lineage.Turn, i.Continuation = "none", true })
	h.check(b.Retry && !b.CountDwell && b.Pending != nil && !b.Pending.PT, "wanted an exact retry of a confirmed route")
	h.check(h.settle(2, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} }), "exact retry did not settle")
	r := h.read()
	h.check(r.Pin.Seq == b.Seq && r.Auto != nil && r.Vote.Dwell == prior.Vote.Dwell && r.Vote.M == 0, "exact retry learned on success: %+v", r.Vote)
}

func autoTableNoneToOverride(h scenario) {
	prior := settleMeasuredTableNone(h)
	b := h.autoBegin(2, 2, func(i *state.BeginInput) { i.NewAsk, i.Auto.ExplicitTierPin = true, new(contract.TierHigh) })
	h.check(b.Reason == contract.ReasonPinModel && !b.AcquiredLease, "wanted a lease-free explicit override")
	commit := h.autoCommit(2, b, func(i *state.CommitInput) { i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh} })
	r := h.read()
	h.check(!commit.Conflict && r.Auto != nil && r.Auto.Tmp.Value != nil && r.Auto.Tmp.Value.Tier == contract.TierHigh && r.Vote.M == 0, "override did not commit with fresh history")
	b = h.autoBegin(3, 3, ask)
	h.check(b.Record.Vote.M == 0 && reflect.DeepEqual(prior.Pin, b.Record.Pin), "temporary override inherited measured history or changed the automatic pin")
}

func autoTableNoneToFailedReview(h scenario) {
	prior := settleMeasuredTableNone(h)
	b := h.autoBegin(2, 2, reviewEvery(2))
	h.check(b.Reason == contract.ReasonReview && b.AcquiredLease, "wanted first Auto review")
	h.check(!h.rate(2, nil, nil) && h.read().Lease == nil, "failed review did not release its lease")
	b = h.autoBegin(3, 3, ask)
	h.check(b.AcquiredLease && b.Record.Vote.M == 0 && reflect.DeepEqual(prior.Pin, b.Record.Pin), "failed review carried measured Table history into first Auto ask")
}

func autoShadowRecoveryRetainsHistory(h scenario) {
	b := h.autoBegin(1, 2, func(i *state.BeginInput) { i.Continuation, i.Shadow, i.Lineage.Turn = true, true, "continuation" })
	h.autoCommit(1, b, func(i *state.CommitInput) { i.Auto = nil; i.Pending.AutoShadow = true })
	h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} })
	b = h.autoBegin(2, 3, func(i *state.BeginInput) { i.NewAsk, i.Shadow = true, true })
	h.check(b.Record.Vote.M == 1, "shadow recovery lost its measured history")
}

func autoBusyAfterRecovery(h scenario) {
	b := h.autoBegin(1, 2, func(i *state.BeginInput) { i.Continuation, i.Lineage.Turn = true, "continuation" })
	h.autoCommit(1, b, func(i *state.CommitInput) { i.Auto = nil; i.Pending.AutoRecovery = true; i.KeepLease = true })
	b = h.autoBegin(2, 3, func(i *state.BeginInput) { i.NewAsk, i.AliasDefault.PT = true, true })
	h.check(b.Reason == contract.ReasonLeaseBusy && b.Pending.PT && !b.Record.Lin.Recover, "wanted busy live passthrough outside recovery")
	h.settle(2, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} })
	r := h.read()
	h.check(r.Vote.M == 0 && r.Vote.Route == nil && r.Auto != nil, "live alias learned while the recovery lease was busy")
}

func autoBusyEligibleAskSetsHistory(h scenario) {
	b := h.autoBegin(1, 1, ask)
	h.autoCommit(1, b, func(i *state.CommitInput) { i.KeepLease, i.Pending.PT = true, true })
	h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} })
	r := h.read()
	h.check(r.Lease != nil && r.Pin != nil && r.Vote.M == 0, "wanted an alias success with a held lease but no selected history")
	b = h.autoBegin(2, 2, ask)
	h.check(b.Reason == contract.ReasonLeaseBusy && b.NewAsk && b.CountDwell && b.Pending != nil && !b.Pending.PT, "wanted a distinct busy ask reusing the explicit pin")
	h.commit(2, b, func(i *state.CommitInput) { i.Restage, i.CountDwell, i.CountAsk = true, b.CountDwell, b.NewAsk })
	h.check(h.read().Vote.M == 1, "eligible pinned ask did not install selected history")
}

func autoBusyAskCountsHistoryAndDwell(h scenario) {
	prior := settleMeasuredTableNone(h)
	b := h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) { i.KeepLease, i.Pending.PT = true, true })
	h.check(h.settle(2, contract.OutcomeSuccess, nil), "alias did not confirm the pinned pair")
	b = h.autoBegin(3, 3, ask)
	h.check(b.Reason == contract.ReasonLeaseBusy && b.CountDwell && b.Record.Vote.M == 0, "wanted an eligible busy ask with a fresh history flag")
	retry := h.autoBegin(4, 3, ask)
	h.check(retry.Retry && !retry.CountDwell, "exact retry cannot count dwell")
	h.check(h.settle(4, contract.OutcomeSuccess, nil), "exact retry did not confirm the primary")
	confirmed := h.read()
	h.check(confirmed.Vote.M == 0 && confirmed.Vote.Dwell == prior.Vote.Dwell, "confirmation changed history before selection")
	c := h.commit(3, b, func(i *state.CommitInput) {
		i.Ver, i.Pending, i.Restage, i.DwellOnly, i.CountDwell, i.CountAsk = *confirmed.Ver, *b.Pending, true, true, true, true
	})
	r := h.read()
	h.check(!c.Conflict && r.Vote.M == 1 && r.Vote.Dwell == prior.Vote.Dwell+1 && r.Vote.From == prior.Vote.From, "busy ask did not record both history and dwell: %+v", r.Vote)
}

func autoRecoveryObservesBehindProposal(h scenario) {
	b := h.autoBegin(1, 2, func(i *state.BeginInput) { i.Continuation, i.Lineage.Turn = true, "continuation" })
	h.autoCommit(1, b, func(i *state.CommitInput) { i.Auto = nil; i.Pending.AutoRecovery = true })
	b = h.autoBegin(2, 3, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) { i.Pending.A = proposal(contract.ModeBalanced, 1, nil, nil) })
	h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) {
		i.Usage = &contract.Usage{Input: 10, Output: 5}
		i.OutputFingerprint = new(digest(1))
	})
	r := h.read()
	h.check(r.Pin.Proposal.N == 2 && *r.Auto.Obs == 1 && len(r.Cache) == 0 && len(r.Output) == 0 && len(r.Prov) == 1 && r.Prov[0].Fingerprint == digest(1), "newer proposal suppressed recovery provenance or inherited its usage")
}

func autoNonePassthrough(h scenario) {
	b := h.autoBegin(1, 1, func(i *state.BeginInput) { i.Lineage.Turn, i.Continuation, i.AliasDefault.PT = "none", true, true })
	h.check(b.Pending != nil && b.Pending.PT && !b.OpeningRecovery, "wanted a fresh unscoped advice path")
	h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} })
	r := h.read()
	h.check(r.Vote.M == 0 && r.Vote.Route == nil && r.Pin != nil, "a live Auto passthrough produced selection history: %+v", r.Vote)
}

func autoFirstLeasePassthrough(h scenario) {
	first := h.autoBegin(1, 1, ask)
	h.check(first.AcquiredLease && first.Record.Auto.Demand == nil, "wanted a partial Auto record")
	for _, n := range []int{2, 3} {
		shadow := n == 3
		b := h.autoBegin(n, uint64(n), func(i *state.BeginInput) { // #nosec G115 -- Positive test ordinals.
			i.NewAsk, i.Shadow, i.AliasDefault.PT = true, shadow, true
		})
		h.check(b.Reason == contract.ReasonLeaseBusy, "wanted a busy ask")
		if shadow {
			// Flow restages the alias after Begin rebuilds the live case's pin.
			h.commit(n, b, func(i *state.CommitInput) { i.Restage, i.Pending.PT = true, true })
		}
		p := h.read().Pend[id(n)]
		h.check(p.PT && p.AutoShadow == shadow, "busy alias lost its passthrough or rollout marker")
		h.settle(n, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} })
		r := h.read()
		h.check((r.Vote.M == 1) == shadow && (r.Vote.Route != nil) == shadow && r.Auto.Demand == nil, "busy alias learned under the wrong engine: %+v", r.Vote)
	}
}

func autoConcurrentLeaseFreePassthrough(h scenario) {
	explicit := func(i *state.BeginInput) {
		i.NewAsk, i.AliasDefault.PT, i.Auto.ExplicitTierPin = true, true, new(contract.TierHigh)
	}
	a, b := h.autoBegin(1, 1, explicit), h.autoBegin(2, 1, explicit)
	h.check(a.Mode == state.ModeDecide && b.Mode == state.ModeDecide && !a.AcquiredLease && !b.AcquiredLease, "wanted two lease-free decisions")
	for idx, original := range []state.BeginResult{a, b} {
		n := idx + 1
		h.check(h.autoCommit(n, original, nil).Conflict, "expected original decision to lose")
		retry := h.autoBegin(n, 1, func(i *state.BeginInput) { explicit(i); i.ConflictRetry = true })
		h.check(retry.Retry && retry.Record.Pend[id(n)].PT && retry.Record.Auto != nil, "live conflict retry did not mark staged passthrough")
	}
	for _, n := range []int{1, 2} {
		h.check(h.settle(n, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} }), "live passthrough did not settle")
	}
	r := h.read()
	h.check(r.Vote.M == 0 && r.Vote.Route == nil && r.Vote.Dwell == 0, "live passthrough learned selection state: %+v", r.Vote)
}

func autoShadowRetryKeepsPendingTableLearning(h scenario) {
	none := func(i *state.BeginInput) { i.Lineage.Turn, i.Continuation, i.AliasDefault.PT = "none", true, true }
	h.begin(1, 1, none)
	b := h.autoBegin(2, 1, func(i *state.BeginInput) { none(i); i.Shadow = true })
	h.check(b.Retry && b.Record.Pend[id(1)].PT && b.Record.Pend[id(2)].AutoShadow, "wanted both engine snapshots")
	h.check(h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} }), "older Table passthrough did not settle")
	r := h.read()
	h.check(r.Vote.M == 1 && r.Vote.Route != nil, "shadow retry suppressed Table passthrough learning: %+v", r.Vote)
}

func autoShadowBusyAfterRecoveryKeepsLease(h scenario, settled bool) {
	b := h.autoBegin(1, 2, func(i *state.BeginInput) { i.Continuation, i.Shadow, i.Lineage.Turn = true, true, "continuation" })
	h.autoCommit(1, b, func(i *state.CommitInput) {
		i.Auto, i.KeepLease, i.Pending.AutoShadow, i.Pending.E = nil, true, true, ""
	})
	wantPending := 3
	if settled {
		h.check(h.settle(1, contract.OutcomeSuccess, nil), "opening shadow recovery did not settle")
		wantPending--
	}
	shadowAsk := func(i *state.BeginInput) { i.NewAsk, i.Shadow, i.AliasDefault.PT = true, true, true }
	b = h.autoBegin(2, 3, shadowAsk)
	h.check(b.Reason == contract.ReasonLeaseBusy && b.Record.Auto != nil && !b.Record.Lin.Recover, "busy shadow ask did not establish the Auto engine")
	if settled {
		// Flow replaces the rebuilt recovery pin with the shadow alias.
		h.check(!h.commit(2, b, func(i *state.CommitInput) { i.Restage, i.Pending.PT = true, true }).Conflict, "alias did not restage")
	}
	b = h.autoBegin(3, 3, shadowAsk)
	h.check(b.Retry && b.Record.Lease != nil && b.Record.Lease.A == id(1) && len(b.Record.Pend) == wantPending && b.Record.Pend[id(2)].AutoShadow, "shadow retry discarded its recovery lease or pending work")
	h.check(!h.rate(1, advice(1, 2, new(uint64(1))), nil), "retained recovery lease rejected its late advice")
	if !settled {
		r := h.read()
		h.check(r.Rate == nil && r.Pend[id(1)].R != nil, "late advice did not wait for recovery success")
		h.check(h.settle(1, contract.OutcomeSuccess, nil), "opening shadow recovery did not settle after late advice")
	}
	r := h.read()
	h.check(r.Rate != nil && r.Rate.N == 1 && bool(r.Rate.Due), "recovery success lost its late advice")
}

func autoShadowConflictWithTable(h scenario, pending int, tableOrder string) {
	none := func(i *state.BeginInput) { i.Lineage.Turn, i.Continuation, i.AliasDefault.PT = "none", true, true }
	explicit := func(i *state.BeginInput) {
		i.NewAsk, i.Shadow, i.AliasDefault.PT, i.Auto.ExplicitTierPin = true, true, true, new(contract.TierHigh)
	}
	var loser state.BeginResult
	if tableOrder != "older" {
		origin := h
		nonePin := func(i *state.BeginInput) { explicit(i); i.Lineage.Turn = "none" }
		if tableOrder == "recreated" {
			// Use an empty namespace in place of an expired scope to avoid time sleeps.
			origin.k[0] ^= 1
			origin.autoBegin(4, 1, nonePin)
		}
		loser = origin.autoBegin(5, 1, nonePin)
		table := h.begin(1, 1, none)
		h.check((table.Seq < loser.Seq) == (tableOrder == "recreated"), "wanted the fixture's Table sequence ordering")
	} else {
		for n := 1; n <= pending; n++ {
			h.begin(n, 1, none)
		}
		loser = h.autoBegin(5, 2, explicit)
		h.autoBegin(6, 2, explicit)
	}
	h.check(h.autoCommit(5, loser, nil).Conflict, "original shadow commit did not lose")
	b := h.autoBegin(5, loser.Record.Lin.C, func(i *state.BeginInput) {
		explicit(i)
		i.ConflictRetry, i.ConflictPending, i.Lineage.Turn = true, loser.Record.Pend, loser.Record.Lin.Turn
	})
	p, staged := b.Record.Pend[id(5)]
	wantStaged := pending == 1 && tableOrder == "older"
	h.check(staged == wantStaged && (!staged || p.PT && p.AutoShadow) && b.Record.Auto == nil, "shadow retry did not respect Table ordering or pending capacity")
	for n := 1; n <= pending; n++ {
		h.check(b.Record.Pend[id(n)].PT, "shadow retry removed Table pending route %d", n)
	}
	measured := func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} }
	h.check(h.settle(1, contract.OutcomeSuccess, measured), "older Table route did not settle")
	h.check(h.settle(5, contract.OutcomeSuccess, measured) == wantStaged, "shadow alias did not settle according to its staging result")
	r := h.read()
	var wantDwell uint64
	if wantStaged {
		wantDwell = 1
	}
	h.check(r.Vote.M == 1 && r.Vote.Dwell == wantDwell, "coexisting routes lost measured history or counted the wrong dwell: %+v", r.Vote)
}

func autoShadowNoneSwitchesToTable(h scenario) {
	b := h.autoBegin(1, 1, func(i *state.BeginInput) {
		i.Lineage.Turn, i.Continuation, i.Shadow, i.AliasDefault.PT = "none", true, true, true
	})
	h.check(b.Record.Auto != nil && b.Record.Pend[id(1)].AutoShadow, "lease-free shadow route did not identify Auto")
	h.check(h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} }), "shadow none did not settle")
	b = h.begin(2, 2, reviewEvery(0))
	h.check(b.NewAsk && b.AcquiredLease && b.Record.Auto == nil && b.Record.Vote.M == 0, "Table inherited shadow Auto history on a switch")
}

func autoConflictKeepsUnmarkedTableRoute(h scenario, stagedBefore bool) {
	none := func(i *state.BeginInput) { i.Lineage.Turn, i.Continuation, i.AliasDefault.PT = "none", true, true }
	explicit := func(i *state.BeginInput) {
		i.NewAsk, i.Auto.ExplicitTierPin, i.AliasDefault.PT = true, new(contract.TierHigh), true
	}
	var loser state.BeginResult
	if stagedBefore {
		h.begin(1, 1, none)
		loser = h.autoBegin(2, 2, explicit)
		h.autoBegin(3, 2, explicit)
	} else {
		loser = h.autoBegin(2, 1, func(i *state.BeginInput) { explicit(i); i.Lineage.Turn = "none" })
		h.begin(1, 1, none)
	}
	h.check(h.autoCommit(2, loser, nil).Conflict, "original Auto commit did not lose")
	b := h.autoBegin(2, loser.Record.Lin.C, func(i *state.BeginInput) {
		explicit(i)
		i.ConflictRetry, i.ConflictPending, i.Lineage.Turn = true, loser.Record.Pend, loser.Record.Lin.Turn
	})
	_, staged := b.Record.Pend[id(2)]
	h.check(!staged && b.Record.Auto == nil && b.Record.Pend[id(1)].PT, "Auto retry claimed the Table scope or removed its route")
	h.check(h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} }), "surviving Table route did not settle")
	h.check(!h.settle(2, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Usage = &contract.Usage{Input: 10} }), "unstaged old Auto retry settled")
	r := h.read()
	h.check(r.Vote.M == 1 && r.Vote.Route != nil && r.Vote.Dwell == 0, "Auto retry suppressed Table settlement learning: %+v", r.Vote)
}

func autoConcurrentSelections(h scenario) {
	// Force the first decision to lose its version after its lease expires.
	loser := h.autoBegin(1, 1, func(i *state.BeginInput) { i.NewAsk, i.LeaseTTL = true, 0 })
	winner := h.autoBegin(2, 2, ask)
	h.check(winner.AcquiredLease, "second ask did not take the expired lease")
	h.autoCommit(2, winner, func(i *state.CommitInput) {
		i.Pending = route(large, "high")
		i.Pending.A = proposal(contract.ModeQuality, 2, nil, new(2.0))
	})
	before := h.read()
	res := h.autoCommit(1, loser, func(i *state.CommitInput) {
		i.Pending = route(large, "high")
		i.Pending.A = proposal(contract.ModeCost, 1, nil, new(3.0))
		i.Pending.V = vote(1, 2, contract.TierHigh)
	})
	h.check(res.Conflict && reflect.DeepEqual(before, h.read()), "stale commit overwrote the winning selection")
	retry := h.autoBegin(1, 1, func(i *state.BeginInput) { i.NewAsk, i.ConflictRetry, i.AliasDefault.PT = true, true, true })
	h.check(retry.Pending.PT && retry.Pending.M == small, "stale retry served the winning lineage's proposal")
	after := h.read()
	h.check(after.Pin.Proposal.N == 2 && reflect.DeepEqual(before.Vote, after.Vote) && reflect.DeepEqual(before.Auto, after.Auto), "stale retry installed selection state")
}

func autoInitialization(h scenario) {
	// §7.3:547–574; plan:131–133. The stored form distinguishes null from absent.
	b := h.autoBegin(1, 1, ask)
	h.check(b.Record.Auto != nil && reflect.DeepEqual(*b.Record.Auto, contract.AutoState{}), "first lease must mark Auto without initializing policy")
	h.autoCommit(1, b, func(i *state.CommitInput) {
		i.Auto.BaselineDemand, i.Auto.IncumbentCapability = 2, new(1.5)
		i.Pending.A = proposal(contract.ModeBalanced, 1, nil, nil)
	})
	a := h.read().Auto
	bytes, err := json.Marshal(a)
	h.check(err == nil && string(bytes) == `{"demand":2,"headroom":false,"demandCause":"classifier","routedDemand":1.5,"seq":0,"mode":"balanced","cat":"`+digest(1)+`","cc":null,"ce":{"n":1,"mode":"balanced","cat":"`+digest(1)+`"},"act":null,"be":false,"fb":null,"ep":null,"obs":0,"tmp":null}`, "initial Auto payload: %s, %v", bytes, err)
	h.settle(1, contract.OutcomeSuccess, nil)
	a = h.read().Auto
	h.check(*a.Mode.Value == contract.ModeBalanced && *a.Cat.Value == digest(1) && *a.Obs == 1, "selected success did not acknowledge identity")
	b = h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) {
		i.Auto.BaselineDemand, i.Auto.IncumbentCapability = 3, new(3.0)
		i.Pending.A = proposal(contract.ModeQuality, 2, new(contract.ChangeMode), nil)
	})
	a = h.read().Auto
	h.check(*a.Demand == 2 && *a.RoutedDemand == 1.5 && *a.Mode.Value == contract.ModeQuality && *a.CC.Value == contract.ChangeMode, "identity selection reseeded demand or lost mode change")
	b = h.autoBegin(3, 1, ask)
	h.autoCommit(3, b, func(i *state.CommitInput) { i.Auto.BaselineDemand = 3 })
	a = h.read().Auto
	h.check(*a.Demand == 3 && *a.RoutedDemand == 3 && *a.Seq == 0 && a.Mode.Value == nil, "unknown capability did not use baseline")
}

func autoDemandOrdering(h scenario) {
	// §7.3:605–639; plan:134–136,153–155.
	h.seedAuto()
	b := h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) {
		i.Pending.A = demand(b.Seq, 2)
		i.Pending.A.Change = proposal(contract.ModeBalanced, 1, nil, nil).Change
	})
	// The newer pinned success confirms the proposal before the older success.
	b = h.autoBegin(3, 3, nil)
	h.commit(3, b, func(i *state.CommitInput) { i.Restage, i.CountDwell = true, b.CountDwell })
	h.settle(3, contract.OutcomeSuccess, func(i *state.SettleInput) {
		i.Usage, i.OutputFingerprint = &contract.Usage{Input: 2, Output: 3}, new(digest(3))
	})
	h.settle(2, contract.OutcomeSuccess, func(i *state.SettleInput) {
		i.Served.Model = large
		i.Usage, i.OutputFingerprint = &contract.Usage{Input: 4, Output: 5}, new(digest(2))
	})
	r := h.read()
	h.check(*r.Auto.Demand == 2 && *r.Auto.Seq == 2 && *r.Auto.RoutedDemand == 1.5 && r.Pin.Seq == 3 && r.Vote.Dwell == 2, "raw and served sequence guards were coupled")
	h.check(len(r.Prov) == 1 && r.Prov[0].Ordinal == 3 && r.Cache[small].Out == 3, "older route replaced newer observations")
	h.check(!h.settle(2, contract.OutcomeSuccess, nil) && h.rate(2, advice(2, 3, new(uint64(2))), nil), "duplicate or stale callback applied")
	h.check(reflect.DeepEqual(r, h.read()), "duplicate or stale callback changed state")
	b = h.autoBegin(4, 4, ask)
	h.autoCommit(4, b, func(i *state.CommitInput) { i.Pending.A = proposal(contract.ModeBalanced, 1, nil, new(2.0)) })
	h.settle(4, contract.OutcomeSuccess, nil)
	r = h.read()
	h.check(*r.Auto.RoutedDemand == 2 && r.Vote.Dwell == 3 && r.Vote.From == 1, "same route could not adopt demand without restarting dwell")
}

func autoChangeFenceAndFallback(h scenario) {
	// §7.3:586–594,627–646; plan:147–150,157–159.
	h.seedAuto()
	for n, mode := range []contract.Mode{contract.ModeCost, contract.ModeQuality, contract.ModeQuality} {
		n += 2
		b := h.autoBegin(n, uint64(n), ask)
		h.autoCommit(n, b, func(i *state.CommitInput) {
			i.Pending.A = proposal(mode, 2, new(contract.ChangeMode), new(2.5))
			i.Pending.FB = &contract.PendingFallback{M: large, E: "low", Tier: new(contract.TierHigh)}
		})
	}
	r := h.read()
	h.check(r.Pend[id(2)].A.Change.CE == 2 && r.Pend[id(3)].A.Change.CE == 3 && r.Pend[id(4)].A.Change.CE == 3, "proposal fence should change only for distinct identity")
	h.settle(2, contract.OutcomeSuccess, func(i *state.SettleInput) {
		i.Usage, i.OutputFingerprint = &contract.Usage{Input: 10, Output: 5}, new(digest(2))
	})
	r = h.read()
	h.check(r.Pin.Proposal.N == 4 && *r.Auto.Obs == 2 && r.Cache[small].Out == 5 && len(r.Output) == 1 && len(r.Prov) == 1 && r.Prov[0].Fingerprint == digest(2),
		"older success failed to record observations behind the new proposal")
	h.settle(3, contract.OutcomeFailure, nil)
	a := h.read().Auto
	h.check(*a.Mode.Value == contract.ModeQuality && *a.RoutedDemand == 2.5 && h.read().Pin.Proposal.N == 4, "older outcome replaced the latest selection")
	h.settle(4, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = large })
	r = h.read()
	h.check(r.Pin.M == large && *r.Pin.Tier == contract.TierHigh && *r.Auto.FB.Value == 4 && r.Pin.Proposal == nil && *r.Auto.Mode.Value == contract.ModeQuality && *r.Auto.RoutedDemand == 2.5 && r.Vote.Dwell == 0, "fallback did not mark reentry or rewrote selection")
	h.check(!h.settle(4, contract.OutcomeFailure, nil) && reflect.DeepEqual(r, h.read()), "late failure invalidated a confirmed fallback")
	for _, n := range []int{5, 6} {
		b := h.autoBegin(n, uint64(n), ask) // #nosec G115 -- The scenario uses the positive ordinals 5 and 6.
		h.autoCommit(n, b, func(i *state.CommitInput) {
			i.Pending = route(large, "low")
			i.Pending.A = proposal(contract.ModeQuality, 2, nil, new(2.5))
			i.Pending.A.FB = new(uint64(4))
		})
		h.check(h.read().Auto.FB.Value == nil, "selection did not clear matching reentry")
		if n == 5 {
			h.settle(5, contract.OutcomeApplyRejected, nil)
			h.check(*h.read().Auto.FB.Value == 4, "rejection consumed reentry")
		}
	}
	h.settle(6, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = large })
	r = h.read()
	h.check(r.Auto.FB.Value == nil && *r.Auto.RoutedDemand == 2.5 && r.Auto.CC.Value == nil && *r.Auto.Mode.Value == contract.ModeQuality && r.Vote.Dwell == 2, "same-route reentry did not acknowledge selection")
	for _, n := range []int{7, 8} {
		b := h.autoBegin(n, uint64(n), ask) // #nosec G115 -- The scenario uses the positive ordinals 7 and 8.
		h.autoCommit(n, b, func(i *state.CommitInput) {
			i.Pending.A = proposal(contract.ModeQuality, 3, new(contract.ChangeCatalog), nil)
			// Neither a new fallback nor an unmatched clear acknowledges the earlier one.
			i.Pending.A.FB = new(uint64(4))
		})
		if n == 7 {
			h.settle(7, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = large })
		}
	}
	h.settle(8, contract.OutcomeSuccess, nil)
	a = h.read().Auto
	h.check(*a.FB.Value == 7 && *a.CC.Value == contract.ChangeCatalog && *a.Cat.Value == digest(3), "new fallback sequence or pending catalog evidence lost")
	for _, n := range []int{9, 10} {
		b := h.autoBegin(n, uint64(n), ask) // #nosec G115 -- Positive test ordinals.
		h.autoCommit(n, b, func(i *state.CommitInput) {
			i.Pending.A = proposal(contract.ModeQuality, 3, nil, new(2.5))
			i.Pending.A.FB = new(uint64(7))
		})
		if n == 9 {
			h.settle(9, contract.OutcomeFailure, nil)
			h.check(*h.read().Auto.FB.Value == 7, "failed reentry lost the original fallback")
		}
	}
	b := h.autoBegin(11, 11, ask)
	h.autoCommit(11, b, func(i *state.CommitInput) { i.Pending.A = proposal(contract.ModeQuality, 3, nil, nil) })
	h.settle(11, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = large })
	h.settle(10, contract.OutcomeFailure, nil)
	h.check(*h.read().Auto.FB.Value == 11, "late reentry failure restored an older fallback")
}

func autoRetryConfirm(h scenario, reentry bool) {
	b := h.autoBegin(1, 1, ask)
	h.autoCommit(1, b, func(i *state.CommitInput) {
		i.Pending.FB = &contract.PendingFallback{M: large, E: "low"}
	})
	h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) {
		if reentry {
			i.Served.Model = large
		}
	})

	b = h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) {
		i.Pending.A = proposal(contract.ModeBalanced, 1, nil, new(2.0))
		if reentry {
			i.Pending.A.FB = new(uint64(1))
		} else {
			i.Pending.M = large
			i.Escalation = &state.Escalation{Failure: contract.FailureSeen{Signature: "a1", Index: new(uint64(1))}, Consumed: true}
			i.Auto.EscalationSelection = state.AutoStronger
		}
	})
	h.settle(2, contract.OutcomeFailure, nil)
	r := h.read()
	h.check(r.Pin == nil && (r.Auto.FB.Value != nil) == reentry && (r.Auto.EP.Value != nil) != reentry, "failure did not reopen the original marker")
	retry := h.autoBegin(3, 2, ask)
	h.check(retry.Retry && retry.ReusedPending && retry.Pending.A != nil, "did not reuse the failed selection")
	h.settle(3, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = retry.Pending.M })
	got := h.read()
	h.check(got.Pin != nil && got.Pin.Seq == 3 && got.Pin.M == retry.Pending.M && got.Pin.Proposal == nil, "retry did not confirm the selected model")
	h.check(got.Auto.EP.Value == nil && got.Auto.FB.Value == nil, "successful retry left a marker pending: %+v", got.Auto)
	h.check(reflect.DeepEqual(r.Vote, got.Vote) && *r.Auto.RoutedDemand == *got.Auto.RoutedDemand, "retry replayed selection state")
}

func autoEscalation(h scenario) {
	// §7.3:621–624,657–670; plan:140–142,151–153,160–161.
	b := h.autoBegin(1, 1, ask)
	h.autoCommit(1, b, func(i *state.CommitInput) { i.Auto.BaselineDemand = 3 })
	h.settle(1, contract.OutcomeSuccess, nil)
	b = h.autoBegin(2, 2, func(i *state.BeginInput) {
		status := &contract.FailureSeen{Signature: "a1", Index: new(uint64(1))}
		i.Continuation, i.RepeatedFailure = true, status
	})
	h.check(b.Mode == state.ModePinned && b.Record.Fail == nil && b.Record.Vote.T == 1, "plain continuation consumed failure")
	escalate := func(index uint64, selection state.AutoEscalationSelection) func(*state.CommitInput) {
		return func(i *state.CommitInput) {
			i.Escalation = &state.Escalation{Failure: contract.FailureSeen{Signature: "a1", Index: &index}, Consumed: true, Hold: 91}
			i.Pending.A = proposal(contract.ModeBalanced, 1, nil, nil)
			i.Auto.EscalationSelection, i.Auto.EscalationHoldTurns = selection, 2
		}
	}
	b = h.autoBegin(3, 3, ask)
	h.autoCommit(3, b, escalate(1, state.AutoExhausted))
	r := h.read()
	h.check(*r.Auto.Demand == 3 && *r.Auto.Headroom && *r.Auto.DemandCause == contract.DemandEscalation && *r.Auto.Seq == 3 && r.Auto.EP.Value == nil && r.Fail.Hold == 4 && r.Vote.ResetN == 3, "maximum demand did not consume an exhausted escalation using base hold")
	b = h.autoBegin(4, 4, ask)
	h.autoCommit(4, b, escalate(1, ""))
	r = h.read()
	h.check(*r.Auto.Seq == 3 && r.Fail.Hold == 4 && r.Vote.ResetN == 3, "identical signature/index restarted hold")
	b = h.autoBegin(5, 5, ask)
	h.autoCommit(5, b, func(i *state.CommitInput) {
		i.Auto.EscalationSelection = state.AutoStronger
		i.Pending.M = large
		i.Pending.A = proposal(contract.ModeBalanced, 1, nil, nil)
	})
	h.settle(5, contract.OutcomeFailure, nil)
	r = h.read()
	h.check(*r.Auto.EP.Value == 5 && *r.Pend[id(5)].A.Esc == 5, "failed headroom retry lost pending acknowledgement")
	b = h.autoBegin(6, 6, ask)
	h.autoCommit(6, b, escalate(2, state.AutoStronger))
	h.settle(5, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = large })
	r = h.read()
	h.check(*r.Fail.Idx == 2 && r.Fail.Hold == 7 && r.Auto.EP.Value == nil && *r.Pend[id(6)].A.Esc == 6 && r.Vote.ResetN == 6, "new occurrence failed to escalate or older ack cleared it")
	h.settle(6, contract.OutcomeApplyRejected, nil)
	r = h.read()
	h.check(r.Pin == nil && r.Auto.EP.Value != nil && *r.Auto.EP.Value == 6, "rejection failed to restore the escalation")
	b = h.autoBegin(7, 7, ask)
	h.autoCommit(7, b, func(i *state.CommitInput) {
		i.Pending.A = proposal(contract.ModeBalanced, 1, nil, nil)
		i.Pending.A.Esc = new(uint64(6))
	})
	h.check(h.read().Auto.EP.Value == nil, "matching selection did not clear escalation")
	h.settle(7, contract.OutcomeSuccess, nil)
	b = h.autoBegin(8, 8, ask)
	h.autoCommit(8, b, escalate(3, state.AutoExhausted))
	b = h.autoBegin(9, 9, ask)
	h.autoCommit(9, b, func(i *state.CommitInput) { i.Pending.A = demand(b.Seq, 1) })
	h.settle(9, contract.OutcomeSuccess, nil)
	a := h.read().Auto
	h.check(*a.Demand == 1 && !*a.Headroom && *a.DemandCause == contract.DemandClassifier && a.EP.Value == nil, "accepted downgrade did not supersede exhausted escalation")
}

func autoSupersededEscalation(h scenario) {
	h.seedAuto()
	for _, n := range []int{2, 3} {
		b := h.autoBegin(n, uint64(n), ask) // #nosec G115 -- Positive test ordinals.
		h.autoCommit(n, b, func(i *state.CommitInput) {
			i.Escalation = &state.Escalation{Failure: contract.FailureSeen{Signature: "a1", Index: &b.Seq}, Consumed: true}
			if n == 2 {
				i.Pending = route(large, "high")
				i.Pending.A = proposal(contract.ModeBalanced, 1, nil, nil)
				i.Auto.EscalationSelection = state.AutoStronger
			} else {
				i.Pending.PT = true // No eligible target for the newer failure.
			}
		})
	}
	h.settle(2, contract.OutcomeFailure, nil)
	r := h.read()
	h.check(r.Pin == nil && *r.Auto.Seq == 3 && r.Auto.EP.Value == nil, "late failure reopened a superseded escalation")
}

func autoTemporary(h scenario) {
	// §7.3:672–701; plan:142–144,155–157,162–165.
	seed := h.seedAuto()
	b := h.autoBegin(2, 2, reviewEvery(1))
	h.autoCommit(2, b, nil)
	reviewExpiry := b.Record.Lease.Exp
	b = h.autoBegin(3, 3, func(i *state.BeginInput) { i.NewAsk, i.Auto.ExplicitTierPin = true, new(contract.TierHigh) })
	h.check(b.Reason == contract.ReasonPinModel && !b.AcquiredLease && b.Record.Lease.A == id(2) && b.Record.Lease.Exp < reviewExpiry, "explicit pin did not expire the held review lease")
	h.check(h.rate(2, advice(2, 2, nil), nil), "superseded review advice was not stale")
	h.autoCommit(3, b, func(i *state.CommitInput) {
		i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh}
		i.Auto.Advice = &state.AutoAdvice{Activity: contract.ActivityDebug, Phase: contract.PhaseExecute}
		i.Pending.R, i.Pending.V = advice(3, 2, new(uint64(3))), vote(3, 2, contract.TierHigh)
		i.Pending.A = demand(3, 3)
	})
	h.settle(3, contract.OutcomeApplyRejected, nil)
	eligible := func(rec state.Record, p contract.Pending) bool {
		return rec.Auto != nil && rec.Auto.Tmp.Value != nil && p.A != nil && p.A.Tmp != nil &&
			*p.A.Tmp == rec.Auto.Tmp.Value.N && rec.Run != nil && p.D == rec.Run.D
	}
	b = h.autoBegin(4, 3, func(i *state.BeginInput) { i.NewAsk = true; i.Auto.TemporaryEligible = eligible })
	h.check(b.Reason == contract.ReasonTmpRefit && !b.AcquiredLease && b.Record.Auto.Tmp.Value.N == 3, "rejected opening did not refit with saved tier")
	h.autoCommit(4, b, func(i *state.CommitInput) {
		i.Pending = route(large, "high")
		i.Pending.FB = &contract.PendingFallback{M: "temp-fallback", E: "high"}
	})
	h.settle(4, contract.OutcomeSuccess, func(i *state.SettleInput) {
		i.Served.Model = "temp-fallback"
		i.OutputFingerprint = new(digest(4))
		i.Usage = &contract.Usage{Input: 1, Output: 9}
	})
	r := h.read()
	h.check(r.Auto.Tmp.Value.Pin.M == "temp-fallback" && r.Auto.Tmp.Value.Pin.E == "high" && *r.Auto.Obs == 4 && r.Auto.FB.Value == nil && r.Auto.Act == nil && r.Vote.Dwell == 2 && r.Vote.T == 1 && reflect.DeepEqual(r.Pin, seed.Pin), "temporary fallback altered automatic route, advice or clock")
	b = h.autoBegin(5, 3, func(i *state.BeginInput) {
		i.Auto.TemporaryEligible = eligible
		i.PinnedFallback = func(_ state.Record, p contract.Pending, _ bool) *contract.PendingFallback {
			if p.M == "temp-fallback" && p.A != nil && p.A.Tmp != nil && *p.A.Tmp == 3 {
				return &contract.PendingFallback{M: large, E: "high"}
			}
			return nil
		}
	})
	h.check(b.Pending.M == "temp-fallback" && *b.Pending.A.Tmp == 3, "same-lineage retry missed settled temporary pin")
	h.check(reflect.DeepEqual(h.read().Pend[id(5)].FB, &contract.PendingFallback{M: large, E: "high"}), "temporary pin fallback missing from staged entry")
	b = h.autoBegin(6, 4, func(i *state.BeginInput) { i.Continuation = true; i.Auto.TemporaryEligible = eligible })
	h.check(b.Reason == contract.ReasonTmpRefit, "explicit continuation reused an eligible route instead of refitting")
	h.autoCommit(6, b, func(i *state.CommitInput) { i.Pending = route(small, "medium") })
	h.settle(6, contract.OutcomeSuccess, nil)
	h.settle(5, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = "temp-fallback" })
	r = h.read()
	h.check(r.Auto.Tmp.Value.Pin.Seq == 6 && r.Vote.Dwell == 3, "older temporary success changed pin or dwell")
	b = h.autoBegin(7, 5, func(i *state.BeginInput) { i.NewAsk, i.Auto.Keyword = true, true })
	h.check(b.Reason == contract.ReasonKeyword && b.AcquiredLease && b.Record.Auto.Tmp.Value == nil && b.Record.Lease.A == id(7), "keyword did not close old override and take the free lease")
	h.autoCommit(7, b, func(i *state.CommitInput) {
		i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierLow, KW: new("think"), Discount: .5}
		i.Auto.Advice = &state.AutoAdvice{Activity: contract.ActivityCode, Phase: contract.PhaseExecute}
	})
	h.settle(7, contract.OutcomeSuccess, nil)
	b = h.autoBegin(8, 6, func(i *state.BeginInput) {
		i.Continuation = true
		i.Auto.TemporaryEligible = eligible
		i.Auto.ToolActivity = func(state.Record) contract.Activity { return contract.ActivityDocs }
	})
	h.check(b.Mode == state.ModePinned && *b.Pending.A.Tmp == 7 && *b.Record.Auto.Act == "code" && *b.Record.Auto.BE, "eligible keyword continuation changed advice or did not use override")
	b = h.autoBegin(9, 7, func(i *state.BeginInput) {
		i.Continuation = true
		i.Auto.TemporaryEligible = func(state.Record, contract.Pending) bool { return false }
	})
	h.check(b.Reason == contract.ReasonTmpRefit && b.Record.Auto.Tmp.Value.Discount == .5, "ineligible keyword did not expose saved refit inputs")
	b = h.autoBegin(10, 8, ask)
	h.check(b.Reason == contract.ReasonNewAsk && b.AcquiredLease && b.Record.Lease.A == id(10) && b.Record.Auto.Tmp.Value == nil && b.Record.Pin.M == seed.Pin.M, "new ask did not take the free lease and resume the parked route")
	before := h.read()
	h.settle(8, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = large })
	r = h.read()
	h.check(r.Auto.Tmp.Value == nil && reflect.DeepEqual(r.Pin, before.Pin) && reflect.DeepEqual(r.Vote, before.Vote), "closed temporary outcome changed parked route or dwell")
	h.check(r.Vote.T == 1 && r.Vote.From == seed.Vote.From && r.Fail == nil && *r.Auto.Demand == 1 && *r.Auto.RoutedDemand == 1.5, "override changed automatic policy")
}

func autoKeywordSupersedesReview(h scenario) {
	h.seedAuto()
	b := h.autoBegin(2, 2, reviewEvery(1))
	h.check(b.Reason == contract.ReasonReview && b.AcquiredLease, "review did not take a lease")
	h.autoCommit(2, b, nil)
	expiry := b.Record.Lease.Exp
	b = h.autoBegin(3, 3, func(i *state.BeginInput) { i.NewAsk, i.Auto.Keyword = true, true })
	h.check(b.Reason == contract.ReasonKeyword && !b.AcquiredLease && b.Record.Lease.A == id(2) && b.Record.Lease.Exp < expiry, "keyword did not bypass and expire the busy review lease")
	h.autoCommit(3, b, func(i *state.CommitInput) {
		i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierLow, KW: new("think")}
	})
	h.check(h.rate(2, advice(2, 2, nil), nil), "superseded review advice was not stale")
	b = h.autoBegin(4, 4, ask)
	h.check(b.Reason == contract.ReasonNewAsk && b.AcquiredLease && b.Record.Lease.A == id(4), "new ask did not take the expired lease")
}

func autoActivityAndReview(h scenario) {
	// §7.3:575–584,647–656; plan:137–140,148–149,159–161.
	b := h.autoBegin(1, 1, ask)
	h.autoCommit(1, b, func(i *state.CommitInput) {
		i.Auto.Advice = &state.AutoAdvice{Activity: contract.ActivityCode, Phase: contract.PhaseExecute}
	})
	h.settle(1, contract.OutcomeSuccess, nil)
	b = h.autoBegin(2, 2, func(i *state.BeginInput) {
		i.Continuation = true
		i.Auto.ToolActivity = func(state.Record) contract.Activity { return contract.ActivityOps }
	})
	h.check(*b.Record.Auto.Act == "ops" && *b.Record.Auto.BE, "ops lost bounded execute")
	b = h.autoBegin(3, 3, func(i *state.BeginInput) {
		i.Continuation = true
		i.Auto.ToolActivity = func(rec state.Record) contract.Activity {
			if rec.Run != nil && rec.Run.M == small && rec.Lin.C == 3 {
				return contract.ActivityDocs
			}
			return ""
		}
	})
	h.check(*b.Record.Auto.Act == "docs" && !*b.Record.Auto.BE && b.Record.Vote.T == 1, "pinned docs did not end bounded execute without ticking")
	b = h.autoBegin(4, 4, reviewEvery(1))
	h.autoCommit(4, b, nil)
	before := h.read()
	h.rate(4, nil, nil)
	h.check(reflect.DeepEqual(before.Auto, h.read().Auto) && h.read().Vote.T == 1, "failed review changed Auto or clock")
	b = h.autoBegin(5, 5, reviewEvery(1))
	h.autoCommit(5, b, nil)
	late := advice(5, 3, nil)
	late.Phase = &contract.Phase{Choice: contract.PhaseExecute, P: .9}
	h.rate(5, late, vote(5, 3, contract.TierLow))
	h.check(reflect.DeepEqual(before.Auto, h.read().Auto) && h.read().Pend[id(5)].R.Phase.Choice == contract.PhaseExecute, "rate changed Auto or lost staged phase")
	h.settle(5, contract.OutcomeSuccess, nil)
	b = h.autoBegin(6, 6, reviewEvery(1))
	h.check(b.Reason == contract.ReasonLateRating && *b.Record.RD == 1 && b.LateRating.Phase == nil && b.LateRating.P.Low == 1 && b.Record.Rate.Phase.Choice == contract.PhaseExecute, "advanced snapshot discarded tier or used stale phase")
	h.autoCommit(6, b, func(i *state.CommitInput) {
		i.Auto.Advice = &state.AutoAdvice{Activity: contract.ActivityCode, Phase: contract.PhaseExecute}
		i.Pending.A = demand(b.Seq, 2)
		i.Pending.V = vote(6, 1, contract.TierLow)
	})
	h.settle(6, contract.OutcomeSuccess, nil)
	r := h.read()
	h.check(*r.Auto.Act == "code" && !*r.Auto.BE && *r.Auto.Demand == 2 && r.Vote.T == 2 && slices.Equal(r.Vote.L, []contract.VoteEntry{{Tier: contract.TierLow, N: 5, K: 3}}), "review consumption lost cap/tier or used stale execute")
	b = h.autoBegin(7, 1, ask)
	h.check(b.Reason == contract.ReasonLineageReset && b.Record.Auto.Demand == nil && *b.Record.Auto.Act == "code" && b.Record.Rate == nil, "lineage did not retain only accepted activity or kept the old review cursor")
	h.autoCommit(7, b, func(i *state.CommitInput) { i.Auto.Advice = &state.AutoAdvice{Phase: contract.PhaseExecute} })
	r = h.read()
	h.check(*r.Auto.Act == "code" && !*r.Auto.BE && *r.Auto.Demand == 1, "no accepted activity did not retain the initialization column")
}

func autoLateAsk(h scenario) {
	// §7.3:647–656: rate uses the originating clock and cap, never a.
	h.seedAuto()
	b := h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) { i.KeepLease = true })
	h.settle(2, contract.OutcomeSuccess, nil)
	before := h.read().Auto
	late := advice(2, 3, new(uint64(2)))
	late.P, late.Cont = contract.TierProbabilities{Low: .8, Medium: .2}, new(contract.Probability(.3))
	h.check(!h.rate(2, late, vote(99, 1, contract.TierLow)), "deadline answer went stale")
	h.check(reflect.DeepEqual(before, h.read().Auto), "rate applied Auto policy state")
	b = h.autoBegin(3, 3, reviewEvery(1))
	h.check(b.Reason == contract.ReasonLateRating && b.LateRating.P.Medium == .2 && *b.LateRating.Cont == .3, "late advice lost its observed probabilities")
	h.autoCommit(3, b, func(i *state.CommitInput) {
		i.Pending.A = demand(3, 2)
		i.Pending.V = vote(3, 1, contract.TierHigh)
	})
	h.settle(3, contract.OutcomeSuccess, nil)
	r := h.read()
	h.check(r.Vote.T == 2 && slices.Equal(r.Vote.L, []contract.VoteEntry{{Tier: contract.TierLow, N: 2, K: 3}}) && *r.Auto.Demand == 2, "late answer spent another clock tick or vote")
}

func autoConflictReplay(h scenario) {
	// §7.3:618–619,625–633: a retry keeps the original decision sequence.
	h.seedAuto()
	b := h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) {
		i.Pending.A = demand(b.Seq, 2)
		i.Pending.A.Accept = new(2.5)
		i.Pending.A.Change = proposal(contract.ModeBalanced, 1, nil, nil).Change
	})
	b = h.autoBegin(3, 2, func(i *state.BeginInput) { i.ConflictRetry = true })
	h.check(b.Reason == contract.ReasonConflictReused && !b.AcquiredLease && b.Pending.Seq == 3 && *b.Pending.A.N == 2, "retry changed its original payload")
	h.settle(3, contract.OutcomeSuccess, nil)
	r := h.read()
	h.settle(2, contract.OutcomeSuccess, nil)
	next := h.read()
	h.check(*next.Auto.Seq == 2 && *next.Auto.Demand == 2 && *next.Auto.RoutedDemand == 2.5 && reflect.DeepEqual(r.Auto, next.Auto), "original settlement replayed Auto state after retry")
}

func autoTemporaryObservations(h scenario) {
	// §7.3:635–639,691–701: the two physical cursors share one observation guard.
	h.seedAuto()
	b := h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, nil)
	b = h.autoBegin(3, 3, func(i *state.BeginInput) { i.NewAsk, i.Auto.ExplicitTierPin = true, new(contract.TierHigh) })
	h.autoCommit(3, b, func(i *state.CommitInput) {
		i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh}
		i.Pending = route(large, "high")
	})
	observe := func(model string, n uint64) func(*state.SettleInput) {
		return func(i *state.SettleInput) {
			i.Served.Model = model
			i.Usage = &contract.Usage{Input: 1, Output: int64(n)} // #nosec G115 -- Only the fixture constants 2 and 3 are passed.
			i.OutputFingerprint = new(digest(n))
		}
	}
	h.settle(3, contract.OutcomeSuccess, observe(large, 3))
	b = h.autoBegin(4, 4, ask)
	h.check(*b.Record.Auto.Obs == 3 && b.Record.Auto.Tmp.Value == nil, "closing override reset observation guard")
	h.settle(2, contract.OutcomeSuccess, observe(small, 2))
	r := h.read()
	h.check(r.Pin.Seq == 2 && *r.Auto.Obs == 3 && len(r.Prov) == 1 && r.Prov[0].Fingerprint == digest(3) && r.Cache[small].Out == 3, "older automatic success did not update its pin independently of observations")
}

func autoEngineSwitch(h scenario) {
	// §7.3:571–573; plan:145–146. Physical observations survive both directions.
	b := h.autoBegin(1, 1, ask)
	h.autoCommit(1, b, func(i *state.CommitInput) {
		i.KeepLease = true
		i.Pending.V = vote(1, 2, contract.TierLow)
	})
	h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) {
		i.Usage, i.OutputFingerprint = &contract.Usage{Input: 1, Output: 5}, new(digest(1))
	})
	before := h.read()
	b = h.begin(2, 1, reviewEvery(1))
	r := b.Record
	h.check(b.Reason == contract.ReasonNewAsk && b.AcquiredLease && r.Auto == nil && r.Vote.T == 0 && r.Vote.ResetN == 1 && len(r.Vote.L) == 0, "table did not start a clean decision on the same lineage")
	h.check(reflect.DeepEqual(r.Pin, before.Pin) && reflect.DeepEqual(r.Cache, before.Cache) && reflect.DeepEqual(r.Prov, before.Prov), "engine switch dropped physical observations")
	h.check(h.rate(1, advice(1, 2, new(uint64(1))), nil), "old Auto callback escaped switch")
	h.commit(2, b, func(i *state.CommitInput) { i.KeepLease = true })
	b = h.autoBegin(3, 2, reviewEvery(1))
	h.check(b.Reason == contract.ReasonNewAsk && b.Record.Lease.A == id(3) && len(b.Record.Pend) == 0 && b.Record.Vote.T == 0, "first Auto decision kept table policy")
	h.check(h.rate(2, advice(2, 3, new(uint64(1))), nil) && !h.settle(2, contract.OutcomeSuccess, nil), "table pending work survived engine change")
	h.autoCommit(3, b, nil)
	r = h.read()
	h.check(*r.Auto.Obs == 1 && *r.Auto.Demand == 1 && r.Vote.T == 1 && r.Cache[small].Out == 5, "Auto did not seed from confirmed observations")
}

func autoConcurrentCommitSettle(h scenario) {
	// AD-52: a race either serializes both writes or reports a visible commit conflict.
	h.seedAuto()
	b := h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) { i.Pending.A = demand(b.Seq, 2) })
	b = h.autoBegin(3, 3, func(i *state.BeginInput) { i.NewAsk, i.Auto.ExplicitTierPin = true, new(contract.TierHigh) })
	before := h.read()
	var committed state.CommitResult
	var settled state.SettleResult
	var commitErr, settleErr error
	start := make(chan struct{})
	var ready sync.WaitGroup
	ctx := h.t.Context()
	ready.Go(func() {
		<-start
		committed, commitErr = h.s.Commit(ctx, h.k, state.CommitInput{
			AttemptID: id(3), Ver: b.Ver, Point: b.Reason, Pending: route(large, "high"), ScopeTTL: ttl, PendingTTL: ttl,
			Auto: &state.AutoCommitInput{Temporary: &contract.AutoTemporary{Tier: contract.TierHigh}},
		})
	})
	ready.Go(func() {
		<-start
		settled, settleErr = h.s.Settle(ctx, h.k, state.SettleInput{
			AttemptID: id(2), Kind: contract.OutcomeSuccess, ScopeTTL: ttl, Served: &state.ServedRoute{Model: small, Domain: "synthetic"},
		})
	})
	close(start)
	ready.Wait()
	h.check(commitErr == nil && settleErr == nil, "concurrent writes: commit=%v settle=%v", commitErr, settleErr)
	r := h.read()
	h.check(settled.Applied && *r.Auto.Seq == 2 && *r.Auto.Demand == 2, "interleaved commit lost settlement")
	if committed.Conflict {
		h.check(*r.Ver == *before.Ver+1 && r.Auto.Tmp.Value == nil, "conflicted commit wrote Auto state")
	} else {
		h.check(*r.Ver == *before.Ver+2 && *r.Pend[id(3)].A.Tmp == 3 && r.Auto.Tmp.Value.N == 3, "successful interleaving lost override or a version")
	}
}

func autoExplicitPinBeatsKeyword(h scenario) {
	b := h.autoBegin(1, 1, func(i *state.BeginInput) { i.NewAsk, i.Auto.Keyword = true, true })
	h.autoCommit(1, b, func(i *state.CommitInput) {
		i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh, KW: new("think")}
	})
	h.settle(1, contract.OutcomeSuccess, nil)
	b = h.autoBegin(2, 2, func(i *state.BeginInput) {
		i.Continuation, i.Auto.ExplicitTierPin = true, new(contract.TierHigh)
		i.Auto.TemporaryEligible = func(state.Record, contract.Pending) bool { return true }
	})
	h.check(b.Mode == state.ModeDecide && b.Reason == contract.ReasonPinModel && !b.AcquiredLease, "keyword masked explicit pin at the same tier")
	h.autoCommit(2, b, func(i *state.CommitInput) { i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh} })
	r := h.read()
	h.check(r.Auto.Tmp.Value.N == 2 && r.Auto.Tmp.Value.KW == nil && *r.Pend[id(2)].A.Tmp == 2 && r.Vote.T == 0, "explicit pin did not replace keyword without ticking")
}

func autoConflictUsesConfirmedTempPin(h scenario) {
	b := h.autoBegin(1, 1, func(i *state.BeginInput) { i.NewAsk, i.Auto.ExplicitTierPin = true, new(contract.TierHigh) })
	h.autoCommit(1, b, func(i *state.CommitInput) {
		i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh}
		i.Pending.M = large
	})
	h.settle(1, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = large })
	b = h.autoBegin(2, 2, reviewEvery(1))
	h.autoCommit(2, b, func(i *state.CommitInput) { i.Pending.M = "ineligible" })
	b = h.autoBegin(3, 2, func(i *state.BeginInput) {
		i.ConflictRetry = true
		i.Auto.TemporaryEligible = func(_ state.Record, p contract.Pending) bool { return p.M != "ineligible" }
	})
	h.check(b.Reason == contract.ReasonConflictReused && b.Pending != nil && b.Pending.M == large && *b.Pending.A.Tmp == 1, "conflict retry skipped eligible confirmed temporary pin")
}

func autoReviewSnapshotLifecycle(h scenario) {
	h.seedAuto()
	b := h.autoBegin(2, 2, reviewEvery(1))
	h.check(b.Reason == contract.ReasonReview, "review did not launch")
	h.autoCommit(2, b, nil)
	r := advice(2, 3, nil)
	r.Phase = &contract.Phase{Choice: contract.PhaseExecute, P: .9}
	h.check(!h.rate(2, r, nil), "live review answer went stale")
	h.settle(2, contract.OutcomeSuccess, nil)
	b = h.autoBegin(3, 2, reviewEvery(1))
	h.check(b.Mode == state.ModePinned && bool(b.Record.Rate.Due) && b.Record.Rate.Phase.Choice == contract.PhaseExecute && b.Record.Vote.T == 1, "exact retry lost the review answer or ran a new decision")
	b = h.autoBegin(4, 3, reviewEvery(1))
	h.check(b.Reason == contract.ReasonLateRating && b.LateRating.Phase == nil && b.LateRating.Tier == r.Tier && b.LateRating.K == 3, "appended turn did not drop only phase")
}

func autoOldTablePendingIsFenced(h scenario) {
	// Before any Auto decision, an indistinguishable Table pending success cannot initialize Auto.
	h.begin(1, 1, nil)
	h.autoBegin(2, 2, reviewEvery(0))
	h.check(h.settle(1, contract.OutcomeSuccess, nil) && h.read().Auto == nil, "old Table success initialized Auto")
	b := h.begin(3, 3, ask)
	h.commit(3, b, func(i *state.CommitInput) { i.KeepLease = true })
	b = h.autoBegin(4, 4, ask)
	h.autoCommit(4, b, nil)
	before := h.read()
	h.check(!h.settle(3, contract.OutcomeSuccess, nil), "old Table pending success survived a detected switch")
	h.check(h.rate(3, advice(3, 3, new(uint64(1))), vote(3, 3, contract.TierLow)), "old Table rating survived a detected switch")
	h.check(reflect.DeepEqual(h.read(), before), "old Table callbacks changed the new Auto record")
}

func autoOldAutoPendingIsFenced(h scenario) {
	b := h.autoBegin(1, 1, ask)
	h.autoCommit(1, b, func(i *state.CommitInput) { i.Pending.A = demand(b.Seq, 2); i.KeepLease = true })
	r := h.read()
	h.check(r.Pend[id(1)].A != nil && r.Auto != nil, "missing old Auto pending work")
	b = h.begin(2, 2, ask)
	h.check(b.Record.Auto == nil && len(b.Record.Pend) == 0, "Table begin did not drop Auto state and pending work")
	h.commit(2, b, nil)
	before := h.read()
	h.check(!h.settle(1, contract.OutcomeSuccess, nil) && h.rate(1, advice(1, 3, new(uint64(1))), nil), "old Auto work escaped switch")
	h.check(reflect.DeepEqual(h.read(), before), "stale Auto callbacks changed the new Table record")
}

func autoTemporaryPassthroughNeedsEligibility(h scenario) {
	b := h.autoBegin(1, 1, func(i *state.BeginInput) { i.NewAsk, i.Auto.ExplicitTierPin = true, new(contract.TierHigh) })
	h.autoCommit(1, b, func(i *state.CommitInput) {
		i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh}
		i.Pending = contract.Pending{M: small, E: "none", D: "synthetic", PT: true}
	})
	b = h.autoBegin(2, 1, func(i *state.BeginInput) {
		i.Auto.TemporaryEligible = func(_ state.Record, p contract.Pending) bool { return p.PT }
	})
	h.check(b.Mode == state.ModePinned && b.Pending != nil && b.Pending.PT, "eligible passthrough was not replayed")
	b = h.autoBegin(3, 1, func(i *state.BeginInput) {
		i.Auto.TemporaryEligible = func(state.Record, contract.Pending) bool { return false }
	})
	h.check(b.Mode == state.ModeDecide && b.Reason == contract.ReasonTmpRefit && b.Pending == nil, "ineligible passthrough did not refit")
}

func autoContinuationRun(h scenario) {
	h.seedAuto()
	b := h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) {
		i.Pending = route(large, "high")
		i.Pending.D = "other"
	})
	b = h.autoBegin(3, 3, reviewEvery(0))
	h.check(b.Pending != nil && b.Pending.M == large && b.Pending.D == "other" &&
		b.PrevRun != nil && b.PrevRun.O == 2 && b.PrevRun.M == large &&
		b.ProvisionalPin != nil && b.ProvisionalPin.M == large && b.Record.Pin.M == small,
		"Auto continuation lost the pre-stage run or promoted the unsettled route: %+v", b)
}

func autoRebuiltPinFallback(h scenario) {
	h.seedAuto()
	fallback := contract.PendingFallback{M: large, E: "high"}
	first := h.autoBegin(2, 1, func(i *state.BeginInput) {
		i.PinnedFallback = func(rec state.Record, p contract.Pending, _ bool) *contract.PendingFallback {
			if rec.Pin != nil && p.M == rec.Pin.M && p.E == rec.Pin.E && p.D == rec.Pin.D {
				return &fallback
			}
			return nil
		}
	})
	h.check(!first.ReusedPending && first.Pending != nil && reflect.DeepEqual(h.read().Pend[id(2)].FB, &fallback),
		"settled pin fallback missing from staged entry: %+v", first)
	second := h.autoBegin(3, 1, func(i *state.BeginInput) {
		i.PinnedFallback = func(state.Record, contract.Pending, bool) *contract.PendingFallback { return nil }
	})
	h.check(second.ReusedPending && second.Pending != nil && reflect.DeepEqual(second.Pending.FB, &fallback),
		"retry did not copy the already staged fallback: %+v", second)
}

func autoRestageAcknowledgement(h scenario) {
	h.seedAuto()
	b := h.autoBegin(2, 2, ask)
	h.autoCommit(2, b, func(i *state.CommitInput) {
		i.Pending.A = proposal(contract.ModeBalanced, 1, nil, new(3.0))
		i.Pending.A.N, i.Pending.A.Demand = new(b.Seq), new(uint8(2))
		i.Pending.A.DemandCause, i.Pending.A.Headroom = new(contract.DemandClassifier), new(false)
	})
	b = h.autoBegin(3, 2, ask)
	h.check(b.Pending != nil && b.Pending.A != nil && b.Pending.A.Accept != nil && *b.Pending.A.Accept == 3, "retry did not retain proposal")
	result := h.commit(3, b, func(i *state.CommitInput) {
		i.Restage = true
		i.Pending = route(large, "high")
	})
	h.check(!result.Conflict, "restage unexpectedly conflicted")
	p := h.read().Pend[id(3)]
	h.check(p.A != nil && p.A.Accept == nil && p.A.Change == nil && *p.A.Demand == 2 && *p.A.N == b.Seq-1,
		"restage attached old route acceptance to %s or discarded raw demand: %+v", p.M, p.A)
	h.settle(3, contract.OutcomeSuccess, func(i *state.SettleInput) { i.Served.Model = large })
	r := h.read()
	h.check(*r.Auto.Demand == 2 && *r.Auto.RoutedDemand == 3 && *r.Auto.Cat.Value == digest(1) && r.Pin.M == large,
		"restaged success rewrote selection evidence")
}

func autoShadowTemporary(h scenario) {
	b := h.autoBegin(1, 1, func(i *state.BeginInput) {
		i.NewAsk, i.Shadow, i.Auto.ExplicitTierPin = true, true, new(contract.TierHigh)
	})
	h.autoCommit(1, b, func(i *state.CommitInput) {
		i.Auto.Shadow = true
		i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh}
		i.Pending.PT = true
	})
	r := h.read()
	h.check(r.Auto.Tmp.Value != nil && r.Auto.Tmp.Value.N == 1 && r.Pend[id(1)].A == nil && r.Pend[id(1)].AutoShadow && r.Vote.T == 0,
		"shadow override lost metadata, ticked, or tagged the alias: %+v", r)
	h.settle(1, contract.OutcomeSuccess, nil)
	r = h.read()
	h.check(r.Auto.Tmp.Value.Pin == nil && r.Pin.M == small, "shadow alias success settled the temporary pin")

	b = h.autoBegin(2, 2, func(i *state.BeginInput) {
		i.NewAsk, i.Auto.ExplicitTierPin = true, new(contract.TierHigh)
	})
	h.autoCommit(2, b, func(i *state.CommitInput) {
		i.Auto.Temporary = &contract.AutoTemporary{Tier: contract.TierHigh}
		i.Pending = route(large, "high")
	})
	b = h.autoBegin(3, 2, func(i *state.BeginInput) {
		i.NewAsk, i.Shadow = true, true
		i.AliasDefault.PT = true
		i.Auto.TemporaryEligible = func(_ state.Record, _ contract.Pending) bool { return true }
	})
	h.check(b.Pending != nil && b.Pending.A != nil && b.Pending.A.Tmp != nil && b.Record.Pend[id(3)].A == nil && b.Record.Pend[id(3)].PT && b.Record.Pend[id(3)].AutoShadow && b.Record.Pend[id(3)].M == small && b.Record.Run.M == small,
		"shadow retry did not separate temporary proposal from the staged payload: %+v", b)
	res := h.commit(3, b, func(i *state.CommitInput) { i.Restage, i.Pending.PT = true, true })
	h.check(!res.Conflict && h.read().Pend[id(3)].AutoShadow, "restage lost the captured rollout")
}

func autoHorizon(h scenario) {
	askWithHistory := func(i *state.BeginInput) { ask(i); i.Auto.AdaptiveEconomics = true }
	continuation := func(i *state.BeginInput) { i.Continuation = true; i.Auto.AdaptiveEconomics = true }
	selectAsk := func(n int, b state.BeginResult, phase contract.PhaseChoice) state.CommitResult {
		return h.autoCommit(n, b, func(i *state.CommitInput) {
			i.Auto.AdaptiveEconomics = true
			i.Auto.Advice = &state.AutoAdvice{Phase: phase}
			i.Pending.A = proposal(contract.ModeBalanced, 1, nil, nil)
			i.Pending.V = vote(b.Seq, 2, contract.TierLow)
		})
	}
	first := h.autoBegin(1, 1, askWithHistory)
	h.check(first.Record.Auto.Horizon == nil, "marker has history")
	selectAsk(1, first, contract.PhaseProduce)
	h.autoBegin(2, 1, ask) // Exact retry after a reload must not clear history.
	h.autoBegin(3, 2, continuation)
	h.autoBegin(4, 2, continuation)
	h.autoBegin(5, 2, func(i *state.BeginInput) { continuation(i); i.ConflictRetry = true })
	h.settle(3, contract.OutcomeFailure, nil)
	h.settle(1, contract.OutcomeSuccess, nil)
	r := h.read()
	x := r.Auto.Horizon
	h.check(x != nil && x.Active == contract.PhaseProduce && x.Count == 2 && len(x.Samples) == 0 && len(r.Vote.L) == 1, "retries or outcome counted: %+v", x)
	ask2 := h.autoBegin(6, 3, askWithHistory)
	x = ask2.Record.Auto.Horizon
	h.check(x.Active == "" && x.Count == 0 && slices.Equal(x.Samples[contract.PhaseProduce], []uint32{2}), "boundary did not close before selection: %+v", x)
	x.Samples[contract.PhaseProduce][0] = 99
	x.Samples[contract.PhaseVerify] = []uint32{88}
	h.autoBegin(7, 4, continuation)
	h.check(selectAsk(6, ask2, contract.PhaseReport).Conflict, "stale commit won")
	h.autoBegin(6, 3, func(i *state.BeginInput) { askWithHistory(i); i.ConflictRetry = true })
	x = h.read().Auto.Horizon
	h.check(x.Active == "" && len(x.Samples) == 1 && slices.Equal(x.Samples[contract.PhaseProduce], []uint32{2}), "conflict or snapshot mutation changed history: %+v", x)
	selectAsk(8, h.autoBegin(8, 5, askWithHistory), contract.PhaseVerify)
	h.settle(8, contract.OutcomeApplyRejected, nil)
	selectAsk(9, h.autoBegin(9, 6, askWithHistory), contract.PhaseProduce)
	b := h.autoBegin(10, 7, askWithHistory)
	x = b.Record.Auto.Horizon
	h.check(x.Count == 0 && slices.Equal(x.Samples[contract.PhaseProduce], []uint32{2, 1}) && slices.Equal(x.Samples[contract.PhaseVerify], []uint32{1}), "lost per-phase samples: %+v", x)
	// Close four more produce windows, including a three-request one. Only
	// the first produce count is evicted, and verify is left intact.
	selectAsk(10, b, contract.PhaseProduce)
	h.autoBegin(11, 8, continuation)
	h.autoBegin(12, 9, continuation)
	for n := 13; n <= 16; n++ {
		selectAsk(n, h.autoBegin(n, uint64(n-3), askWithHistory), contract.PhaseProduce)
	}
	x = h.read().Auto.Horizon
	h.check(slices.Equal(x.Samples[contract.PhaseProduce], []uint32{1, 3, 1, 1, 1}) && slices.Equal(x.Samples[contract.PhaseVerify], []uint32{1}), "wrong eviction or phase order: %+v", x)
	shadow := h.autoBegin(17, 14, func(i *state.BeginInput) { continuation(i); i.Shadow = true })
	h.check(shadow.Record.Auto.Horizon == nil, "shadow kept history")
	selectAsk(18, h.autoBegin(18, 15, askWithHistory), contract.PhaseReason)
	h.check(h.autoBegin(19, 16, reviewEvery(0)).Record.Auto.Horizon == nil, "disabled option kept history")
	selectAsk(20, h.autoBegin(20, 17, askWithHistory), contract.PhaseReason)
	h.check(h.autoBegin(21, 1, askWithHistory).Record.Auto.Horizon == nil, "reset kept history")
}
