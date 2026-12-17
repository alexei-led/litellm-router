package state

import (
	"maps"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

const pendingLimit = 4

func value[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

func bump(rec *Record) { rec.Ver = new(value(rec.Ver) + 1) }

func millis(now time.Time) uint64 { return uint64(max(0, now.UnixMilli())) }

// Begin applies the lineage table and ordered checks in §7.3. It never mutates
// the input. Unchanged fields can share storage with it; treat both as immutable.
func Begin(previous *Record, in BeginInput, now time.Time) (Record, BeginResult) {
	rec := value(previous)
	newAsk := in.NewAsk || previous == nil && in.Child
	lin := rec.Lin
	sameTurn := lin != nil && lin.SameTurn(in.Lineage)
	retry := sameTurn
	inheritedNewAsk := retry && lin.NA
	newAsk = newAsk || inheritedNewAsk
	auto := in.Engine == contract.RolloutAuto
	engineChanged := !auto && rec.Auto != nil ||
		auto && rec.Auto == nil && !value(lin).Recover && (hasTablePolicyState(rec, now) ||
			in.ConflictRetry && unmarkedConflictFence(rec, in, millis(now)))
	// A live lease still owned by this late ask proves that no reset or
	// lease takeover fenced it. Keep the newer lineage and stage separately.
	lateAskRetry := in.ConflictRetry && !engineChanged && in.LateAskRetry && liveLease(rec, in.AttemptID, now)
	// An old-engine retry cannot stage over work that the new engine owns,
	// even if the requests match exactly and the pending map is full.
	staleConflict := in.ConflictRetry && (engineChanged || lin != nil && !retry && !lateAskRetry)
	reset := !in.ConflictRetry && lin != nil && !retry &&
		!(in.Lineage.C > lin.C && matchesPrefix(in.PrefixHash, *lin))
	if reset {
		resetLineage(&rec, in.Lineage.C)
		if in.Engine == contract.RolloutAuto && rec.Rate != nil && rec.Rate.Obs != nil {
			// The review's cursor belongs to the discarded transcript. A
			// review rating cannot retain its advice without the cursor.
			rec.Rate = nil
		}
		newAsk = true
	}

	if !in.ConflictRetry && engineChanged {
		resetEngine(&rec)
		// Policy can reset without treating an anchored tool loop as a new
		// ask. Promotion would bypass the provider/domain guard in Flow.
		anchoredRecovery := !reset && in.Continuation && !in.NewAsk && value(lin).Recover && (rec.Run != nil || rec.Pin != nil)
		if !anchoredRecovery {
			newAsk, retry = true, false
		}
	}

	// Recovery is keyed to the original turn, not the effective rating point.
	recovering := !staleConflict && !in.NewAsk && (in.Lineage.Turn == "continuation" && rec.Run == nil && rec.Pin == nil || !reset && lin != nil && lin.Recover)
	opening := recovering && (rec.Run == nil && rec.Pin == nil || sameTurn && lin.NA)
	if opening {
		newAsk = true
	}

	if auto && !retry && !in.ConflictRetry && rec.Auto != nil && rec.Auto.Horizon != nil {
		a := *rec.Auto
		a.Horizon = advanceHorizon(*a.Horizon, newAsk, in.Auto.AdaptiveEconomics && !in.Shadow)
		rec.Auto = &a
	}

	// §7.3: every begin counts; a new ask (not a retry) clears deferred review.
	rec.N = new(value(rec.N) + 1)
	if !staleConflict && !lateAskRetry {
		lineage := in.Lineage
		lineage.NA = inheritedNewAsk || newAsk && !in.NewAsk
		lineage.Recover = recovering
		if sameTurn {
			lineage.Origin = lin.Origin
		}
		if newAsk && lineage.Origin == nil {
			origin := contract.HistoryOrigin{P: in.AliasDefault.P, Own: in.AliasDefault.Own}
			if rec.Run != nil {
				origin.P, origin.Own = rec.Run.P, rec.Run.Own
			} else if tmp := value(rec.Auto).Tmp.Value; auto && tmp != nil && tmp.Pin != nil {
				origin.P, origin.Own = tmp.Pin.P, tmp.Pin.Own
			} else if rec.Pin != nil {
				origin.P, origin.Own = rec.Pin.P, rec.Pin.Own
			} else {
				origin.Unknown = in.HasAssistant
			}
			if origin.P != "" || origin.Unknown || lineage.Turn != "" {
				lineage.Origin = &origin
			}
		}
		rec.Lin = &lineage
	}
	if rec.Vote == nil {
		rec.Vote = &contract.Vote{L: []contract.VoteEntry{}}
	}
	if rec.RD == nil || newAsk && !retry && !in.ConflictRetry {
		rec.RD = new(uint8(0))
	}
	rec.Pend = livePending(rec.Pend, millis(now))
	if _, found := rec.Pend[in.AttemptID]; staleConflict && found {
		rec.Pend = maps.Clone(rec.Pend)
		delete(rec.Pend, in.AttemptID)
	}
	bump(&rec)

	res := BeginResult{Mode: ModePinned, Reason: contract.ReasonPinned, Ver: *rec.Ver, Seq: *rec.N, NewAsk: newAsk, Retry: retry, OpeningRecovery: opening, RetainedLateAsk: lateAskRetry}
	if in.ConflictRetry {
		res.PriorAttemptSeq = rec.Pend[in.AttemptID].Seq
	}
	var route contract.Pending
	// A stale retry cannot borrow another lineage's unconfirmed selection.
	rebuilt := rec.Pin != nil && (rec.Pin.Proposal == nil || !in.ConflictRetry || retry && !staleConflict)
	if rebuilt {
		p := rec.Pin
		route = contract.Pending{M: p.M, E: p.E, D: p.D, P: p.P, Own: p.Own, Tier: p.Tier}
	} else {
		p := in.AliasDefault
		route = p
	}
	// Exact retries retain the current lineage count. Look below that
	// count for the reply that opened the loop, not at this request's retries.
	shadowConflict := in.Shadow && in.ConflictRetry
	continuing := !shadowConflict && in.Continuation && !newAsk && !staleConflict && lin != nil
	matchesRun := func(p contract.Pending) bool {
		return !continuing || rec.Run == nil || p.D == rec.Run.D && p.P == rec.Run.P
	}
	var prior contract.Pending
	var rebuiltRun bool
	if continuing {
		res.PrevRun = rec.Run
		p, ok := newestPending(rec.Pend, in.AttemptID, nil, func(p contract.Pending) bool {
			return matchesRun(p) && p.Unsettled(rec.Pin) &&
				(retry && p.C < in.Lineage.C || !retry && p.C == lin.C)
		})
		if !ok && rec.Run != nil && (!matchesRun(route) ||
			in.RunCompatible != nil && !in.RunCompatible(*rec.Run, route)) {
			// Pending routes expire sooner than the scope. The last staged
			// route still anchors the open loop; policy rechecks it.
			p, ok = contract.Pending{M: rec.Run.M, E: rec.Run.E, D: rec.Run.D, P: rec.Run.P, Own: rec.Run.Own}, true
			rebuiltRun = true
		}
		if ok {
			prior = p
			res.ProvisionalPin = p.ProvisionalPin(rec.Pin)
		}
	}
	explicit := in.Auto.ExplicitTierPin
	if auto && !retry && !in.ConflictRetry && newAsk && explicit == nil && value(rec.Auto).Tmp.Value != nil {
		a := *rec.Auto
		a.Tmp = present[contract.AutoTemporary](nil)
		rec.Auto = &a
	}
	tmp := value(rec.Auto).Tmp.Value
	sameOverride := tmp != nil && (explicit == nil || tmp.KW == nil && tmp.Tier == *explicit)
	switch {
	case opening:
		// Do not stage a different alias before Flow can verify the saved
		// opening route, even when the first pending entry has expired.
		res.Mode, res.Reason, res.PrevRun = ModeDecide, contract.ReasonNewAsk, rec.Run
		if reset {
			res.Reason = contract.ReasonLineageReset
		}
		if retry && !staleConflict {
			if _, found := rec.Pend[in.AttemptID]; found {
				rec.Pend = maps.Clone(rec.Pend)
				delete(rec.Pend, in.AttemptID)
			}
		}
		if !retry && !in.ConflictRetry {
			decide(&rec, &res, in, now, true, reset)
			res.Mode = ModeDecide
		} else if in.ConflictRetry {
			// Opening repair cannot stage the alias until Flow verifies it.
			res.Mode, res.Reason, res.Record = ModePinned, contract.ReasonConflictReused, rec
			return rec, res
		} else {
			res.Reason = contract.ReasonPinned
		}
	case shadowConflict:
		res.Reason, route, rebuilt = contract.ReasonConflictReused, in.AliasDefault, false
	case auto && explicit != nil && !in.ConflictRetry && (!sameOverride || newAsk && !retry):
		res.Mode, res.Reason = ModeDecide, contract.ReasonPinModel
	case auto && !staleConflict && tmp != nil && (retry || in.ConflictRetry || !newAsk && in.Continuation):
		p, eligible, reused := temporaryRoute(rec, in, retry)
		if !in.ConflictRetry && (!retry && tmp.KW == nil || !eligible) {
			res.Mode, res.Reason = ModeDecide, contract.ReasonTmpRefit
		} else if eligible {
			route = p
			// A reused route belongs to this attempt, not the attempt that changed the active turn.
			route.EffortTurnBefore = nil
			rebuilt = !reused
			res.ReusedPending = reused
		} else {
			route, rebuilt = in.AliasDefault, false
			route.A = &contract.AutoPending{Tmp: &tmp.N}
		}
		if in.ConflictRetry {
			res.Reason = contract.ReasonConflictReused
		}
	case in.ConflictRetry || retry:
		// §7.3: pending-route reuse requires an exact lineage match.
		// Never copy another attempt's rating or vote.
		if retry {
			if p, ok := newestPending(rec.Pend, in.AttemptID, nil, func(p contract.Pending) bool {
				return p.C == rec.Lin.C && matchesRun(p) && (in.ConflictRetry || p.Unsettled(rec.Pin))
			}); ok {
				route = contract.Pending{M: p.M, E: p.E, D: p.D, P: p.P, Own: p.Own, Tier: p.Tier, FB: p.FB, A: p.A, PT: p.PT}
				rebuilt = false
				res.ReusedPending = true
			}
		}
		if in.ConflictRetry {
			res.Reason = contract.ReasonConflictReused
		}
	default:
		decide(&rec, &res, in, now, newAsk, reset)
		if auto && in.Auto.Keyword && newAsk {
			res.Mode, res.Reason = ModeDecide, contract.ReasonKeyword
		} else if auto {
			if rec.Auto != nil && in.Continuation && !newAsk && res.Mode == ModePinned && in.Auto.ToolActivity != nil {
				a := *rec.Auto
				observeToolActivity(&a, in.Auto.ToolActivity(rec))
				rec.Auto = &a
			}
			if res.Reason == contract.ReasonLateRating {
				res.LateRating = cloneRate(rec.Rate)
				if !rec.Rate.MatchesSnapshot(value(rec.Lin).C) {
					res.LateRating.Phase = nil
				}
			}
		}
	}
	// §7.3 checks (3) and (4): return a settleable route even when pinned.
	if res.Mode == ModePinned {
		if res.ProvisionalPin != nil && !res.ReusedPending && (!auto || tmp == nil) {
			route = contract.Pending{M: prior.M, E: prior.E, D: prior.D, P: prior.P, Own: prior.Own, Tier: prior.Tier, FB: prior.FB, PT: auto && prior.PT}
			rebuilt = rebuiltRun
		}
		if !matchesRun(route) && !(auto && tmp != nil) {
			// Do not stage a settled pin from a different domain. Let
			// policy try an eligible route without taking a review lease.
			res.Mode = ModeDecide
			return finishBegin(rec, res, in, now)
		}
		if rebuilt && !route.PT && in.PinnedFallback != nil {
			route.FB = in.PinnedFallback(rec, route, newAsk)
		}
		// A stale retry may answer from the winner but must not attach
		// its outcome to another transcript.
		if !staleConflict {
			count := value(rec.Lin).C
			ratingOnly := lateAskRetry && in.Lineage.C < count
			if ratingOnly {
				count = in.Lineage.C
			}
			route.AutoShadow = auto && in.Shadow
			route.AutoRecovery = auto && !in.Shadow && recovering
			if route.AutoShadow && value(route.A).Tmp != nil {
				// The caller rechecks the proposal, but the open-loop run
				// must only describe the alias that shadow actually serves.
				alias := in.AliasDefault
				alias.AutoShadow = true
				stage(&rec, in.AttemptID, alias, count, ratingOnly, now, in.PendingTTL)
			} else {
				route = stage(&rec, in.AttemptID, route, count, ratingOnly, now, in.PendingTTL)
				res.CountDwell = auto && !in.Shadow && !retry && !in.ConflictRetry && !recovering && !ratingOnly
			}
		}
		res.Pending = &route
	}
	return finishBegin(rec, res, in, now)
}

func finishBegin(rec Record, res BeginResult, in BeginInput, now time.Time) (Record, BeginResult) {
	at := millis(now)
	if res.Mode == ModeDecide && !in.ConflictRetry && !res.OpeningRecovery && supersedesAsk(res.Reason) &&
		rec.Lease != nil && rec.Lease.A != in.AttemptID && rec.Lease.Exp > at {
		// An override or newer ask supersedes the older classifier. A
		// continuation decision still belongs to the existing ask.
		lease := *rec.Lease
		lease.Exp = at
		rec.Lease = &lease
	}
	p := rec.Pend[in.AttemptID]
	if in.Engine == contract.RolloutAuto && rec.Auto == nil && !value(rec.Lin).Recover {
		staged := p.Seq == res.Seq && (p.PT || rec.Pin != nil)
		// Shadow can learn from its own pending flag without reclassifying
		// any surviving Table route. Otherwise mark the engine before Settle.
		if res.AcquiredLease || staged && (!in.Shadow || !hasOtherUnmarkedRoute(rec.Pend, in.AttemptID, at)) {
			markAuto(&rec, in.Shadow)
		}
	}
	res.Record = rec
	return rec, res
}

func matchesPrefix(prefix func(int) (string, bool), lin contract.Lineage) bool {
	if prefix == nil || lin.C > uint64(^uint(0)>>1) {
		return false
	}
	hash, ok := prefix(int(lin.C))
	return ok && hash == lin.H
}

func decide(rec *Record, res *BeginResult, in BeginInput, now time.Time, newAsk, reset bool) {
	continuation := in.Continuation && !newAsk
	review := continuation && !in.TablePin && in.ReviewEveryRequests > 0 && (*rec.N%in.ReviewEveryRequests == 0 || *rec.RD == 1)
	switch {
	case continuation && in.Engine != contract.RolloutAuto && freshFailure(rec.Fail, in.RepeatedFailure):
		// §7.3 check (1) compares table failure signatures only.
		res.Mode, res.Reason = ModeDecide, contract.ReasonEscalation
	case continuation && usableDue(rec.Rate):
		// §7.3 check (2): defer a due review without clearing the stored due bit.
		if review {
			rec.RD = new(uint8(1))
		}
		res.Mode, res.Reason = ModeDecide, contract.ReasonLateRating
	case newAsk && in.Engine != contract.RolloutAuto && in.TablePin:
		res.Mode, res.Reason = ModeDecide, contract.ReasonNewAsk
		if reset {
			res.Reason = contract.ReasonLineageReset
		}
	case newAsk || review:
		// §7.3 check (3): a held lease is not replaced by another attempt.
		if l := rec.Lease; l != nil && l.Exp > millis(now) && l.A != in.AttemptID {
			if newAsk && in.Engine != contract.RolloutAuto && in.TableKeyword {
				res.Mode, res.Reason = ModeDecide, contract.ReasonNewAsk
			} else {
				res.Reason = contract.ReasonLeaseBusy
			}
			return
		}
		rec.Lease = &contract.Lease{A: in.AttemptID, Exp: millis(now.Add(in.LeaseTTL))}
		res.Mode, res.AcquiredLease = ModeDecide, true
		switch {
		case reset:
			res.Reason = contract.ReasonLineageReset
		case newAsk:
			res.Reason = contract.ReasonNewAsk
		default:
			res.Reason = contract.ReasonReview
		}
	}
}

func freshFailure(f *contract.Failure, repeat *contract.FailureSeen) bool {
	if repeat == nil || repeat.Signature == "" {
		return false
	}
	return f == nil || (repeat.Signature != value(f.Esc) && (f.Seen == nil || repeat.Signature != f.Seen.Signature))
}

func usableDue(r *contract.Rate) bool {
	// A reset clears due and drops the old lease, fencing its callbacks.
	return r != nil && bool(r.Due) && r.Validate() == nil
}

func resetLineage(rec *Record, count uint64) {
	// §7.3 lineage reset: keep physical observations, but fence old attempts
	// and ratings and restore fresh measured history.
	rec.Pin, rec.Pend, rec.Prov, rec.Run, rec.Goal, rec.Lease = nil, nil, nil, nil, nil, nil
	rec.EffortChanges, rec.EffortTurn = nil, 0
	rec.RD = new(uint8(0))
	clearDue(rec)
	v := value(rec.Vote)
	v.L, v.ResetN, v.M, v.From = []contract.VoteEntry{}, value(rec.N), 0, min(count, v.From)
	rec.Vote = &v
	if rec.Fail != nil {
		f := *rec.Fail
		f.Esc, f.Idx, f.Seen, f.Hold = nil, nil, nil, 0
		rec.Fail = &f
	}
	if rec.Auto != nil {
		rec.Auto = &contract.AutoState{Act: rec.Auto.Act}
	}
}

// hasTablePolicyState is used only with no Auto marker. A live lease or
// rating can identify Table even before the decision clock advances.
func hasTablePolicyState(rec Record, now time.Time) bool {
	at := millis(now)
	if value(rec.Vote).T > 0 || rec.Lease != nil && rec.Lease.Exp > at || rec.Rate != nil {
		return true
	}
	for _, p := range rec.Pend {
		if p.Exp > at && p.R != nil && (p.Seq == 0 || p.R.Due) {
			return true
		}
	}
	return false
}

// A conflict retry must not claim an unmarked Table route. Shadow can stage
// beside unchanged entries it saw in Begin; its flag separates settlement.
func unmarkedConflictFence(rec Record, in BeginInput, now uint64) bool {
	var hasTableRoute bool
	for id, p := range rec.Pend {
		if id == in.AttemptID || !unmarkedRoute(p, now) {
			continue
		}
		hasTableRoute = true
		old, seen := in.ConflictPending[id]
		// Sequence numbers alone cannot order entries across scope expiry.
		if !in.Shadow || !seen || !unmarkedRoute(old, now) || old.Seq != p.Seq || old.C != p.C || old.Exp != p.Exp || !old.SameRoute(p) {
			return true
		}
	}
	if !hasTableRoute {
		return false
	}
	pend := livePending(rec.Pend, now)
	_, staged := pend[in.AttemptID]
	return !staged && len(pend) >= pendingLimit // Do not evict Table work to stage the alias.
}

func hasOtherUnmarkedRoute(pend map[string]contract.Pending, attempt string, now uint64) bool {
	for id, p := range pend {
		if id != attempt && unmarkedRoute(p, now) {
			return true
		}
	}
	return false
}

func unmarkedRoute(p contract.Pending, now uint64) bool {
	return p.Seq != 0 && p.Exp > now && !p.AutoShadow && !p.AutoRecovery
}

// An engine change keeps a confirmed pin, the current dwell checkpoint and
// observations. It drops a proposed pin without restoring an earlier pin.
func resetEngine(rec *Record) {
	if value(rec.Pin).Proposal != nil {
		rec.Pin = nil // An unconfirmed selection is not a physical observation.
	}
	rec.Auto, rec.Fail, rec.Rate, rec.Lease, rec.Pend = nil, nil, nil, nil, nil
	rec.RD = new(uint8(0))
	v := value(rec.Vote)
	v.L, v.ResetN, v.T, v.M = []contract.VoteEntry{}, value(rec.N), 0, 0
	rec.Vote = &v
}

func clearDue(rec *Record) {
	if rec.Rate != nil && rec.Rate.Due {
		r := *rec.Rate
		r.Due = false // §7.3: clear by omitting the field (AD-18).
		rec.Rate = &r
	}
}

func livePending(pend map[string]contract.Pending, now uint64) map[string]contract.Pending {
	for _, p := range pend {
		if p.Exp <= now {
			pend = maps.Clone(pend)
			maps.DeleteFunc(pend, func(_ string, p contract.Pending) bool { return p.Exp <= now })
			break
		}
	}
	return pend
}

func findPending(pend map[string]contract.Pending, attempt string, count uint64, tmp *contract.AutoTemporary) (contract.Pending, bool) {
	return newestPending(pend, attempt, tmp, func(p contract.Pending) bool { return p.C == count })
}

func newestPending(pend map[string]contract.Pending, attempt string, tmp *contract.AutoTemporary, eligible func(contract.Pending) bool) (contract.Pending, bool) {
	var best contract.Pending
	var key string
	for id, entry := range pend {
		if entry.Seq == 0 {
			continue // Rating-only entries never supply a route.
		}
		tag := value(entry.A).Tmp
		if tmp == nil && tag != nil || tmp != nil && !sameSequence(tag, &tmp.N) {
			continue
		}
		if id != attempt && eligible(entry) && (key == "" || entry.Seq > best.Seq || entry.Seq == best.Seq && id > key) {
			key, best = id, entry
		}
	}
	return best, key != ""
}

func stage(rec *Record, attempt string, p contract.Pending, count uint64, ratingOnly bool, now time.Time, ttl time.Duration) contract.Pending {
	p.Seq, p.C, p.Exp = value(rec.N), count, millis(now.Add(ttl))
	if ratingOnly {
		p.Seq = 0
	}
	// §7.3: evict rating-only entries before the oldest normal route.
	if value(rec.Lin).Recover {
		p = withoutEffort(p)
	}
	rec.Pend = putLimited(livePending(rec.Pend, millis(now)), attempt, p, pendingLimit, func(p contract.Pending) uint64 { return p.Seq })
	if !ratingOnly {
		setRun(rec, p)
	}
	return p
}

func withoutEffort(p contract.Pending) contract.Pending {
	p.EffortBeta = false
	p.E, p.Tier, p.A = "", nil, nil
	if p.FB != nil {
		fb := *p.FB
		fb.E, fb.Tier = "", nil
		p.FB = &fb
	}
	return p
}

func setRun(rec *Record, p contract.Pending) {
	ordinal := p.C
	if rec.Run != nil && rec.Run.D == p.D && rec.Run.P == p.P {
		ordinal = rec.Run.O
	}
	own := p.Own
	if p.FB != nil && value(p.FB.Own) {
		own = p.FB.Own
	} else if p.FB != nil && p.FB.Own == nil && !value(own) {
		own = nil
	}
	rec.Run = &contract.DomainRun{D: p.D, P: p.P, Own: own, O: ordinal, M: p.M, E: p.E, Seq: p.Seq}
}

func putLimited[T any](m map[string]T, key string, val T, limit int, order func(T) uint64) map[string]T {
	result := make(map[string]T, len(m)+1)
	maps.Copy(result, m)
	result[key] = val
	for len(result) > limit {
		var oldest string
		var stamp uint64
		first := true
		for id, entry := range result {
			n := order(entry)
			if first || n < stamp || n == stamp && id < oldest {
				oldest, stamp, first = id, n, false
			}
		}
		delete(result, oldest)
	}
	return result
}
