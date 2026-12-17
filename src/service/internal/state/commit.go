package state

import (
	"maps"
	"slices"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

// Commit applies a decision only at the version returned by Begin (§7.3).
func Commit(rec Record, in CommitInput, now time.Time) (Record, CommitResult) {
	if rec.Ver == nil || *rec.Ver != in.Ver {
		// The loser may release only its own lease. This is a fenced write,
		// not a policy decision, and must not clear a ready rating.
		keepLateAsk := !in.Restage && in.KeepLease && in.KeepLeaseOnConflict &&
			(in.Point == contract.ReasonNewAsk || in.Point == contract.ReasonLineageReset) && liveLease(rec, in.AttemptID, now)
		if !in.Restage && !keepLateAsk && ownsLease(rec, in.AttemptID) {
			rec.Lease = nil
			bump(&rec)
		}
		return rec, CommitResult{Conflict: true, RetainedLease: keepLateAsk}
	}
	if in.Restage {
		p, ok := rec.Pend[in.AttemptID]
		if !ok {
			return rec, CommitResult{Conflict: true}
		}
		if in.DwellOnly {
			if p.Exp <= millis(now) || !p.SameRoute(in.Pending) || !countPinnedSelection(&rec, p, in) {
				return rec, CommitResult{Conflict: true}
			}
			bump(&rec)
			return rec, CommitResult{Run: clone(rec.Run)}
		}
		if p.A != nil && (p.M != in.Pending.M || p.E != in.Pending.E || p.D != in.Pending.D || p.PT != in.Pending.PT) {
			// A different primary cannot acknowledge the old proposal. Raw
			// demand and the temporary tag do not depend on the served pair.
			a := *p.A
			a.Accept, a.Change, a.FB, a.Esc = nil, nil, nil, nil
			p.A = &a
			if a == (contract.AutoPending{}) {
				p.A = nil
			}
		}
		p.M, p.E, p.D, p.P, p.Own, p.Tier, p.FB, p.PT = in.Pending.M, in.Pending.E, in.Pending.D, in.Pending.P, in.Pending.Own, in.Pending.Tier, in.Pending.FB, in.Pending.PT
		p.EffortBeta = in.Pending.EffortBeta
		if value(rec.Lin).Recover {
			p = withoutEffort(p)
		}
		if p.Seq != 0 {
			countPinnedSelection(&rec, p, in)
			stageEffort(&rec, &p, in)
			setRun(&rec, p)
		}
		rec.Pend = maps.Clone(rec.Pend)
		rec.Pend[in.AttemptID] = p
		bump(&rec)
		return rec, CommitResult{Run: clone(rec.Run)}
	}
	p := in.Pending
	v := value(rec.Vote)
	newAsk := in.Point == contract.ReasonNewAsk || in.Point == contract.ReasonLineageReset
	consumesReview := in.Point == contract.ReasonLateRating && rec.Rate != nil && bool(rec.Rate.Due) && rec.Rate.T == nil
	override := autoOverride(in)
	escalation := in.Escalation
	if in.Auto != nil && (override || !(newAsk || consumesReview) ||
		escalation != nil && !freshAutoFailure(rec.Fail, &escalation.Failure)) {
		escalation = nil
	}
	consumesEscalation := escalation != nil && escalation.Consumed && !in.SuppressPolicy
	// §7.3 Decision clock: launch a review without ticking; consume its
	// answer at a new decision clock, unlike a late new-ask answer.
	switch {
	case override:
		p.R, p.V = nil, nil
	case in.Point == contract.ReasonReview:
		rec.RD = new(uint8(0))
		p.R, p.V = nil, nil
	case in.Point == contract.ReasonLateRating:
		p.R = nil
		if consumesReview {
			v.T++
			if p.V != nil {
				p.V = &contract.VoteAdd{N: rec.Rate.N, Add: p.V.Add, K: rec.Rate.K}
			}
		} else {
			p.V = nil
		}
	default:
		if newAsk {
			v.T++
		}
	}
	if e := escalation; e != nil && (consumesEscalation || !e.Consumed) && in.Point != contract.ReasonReview {
		f := value(rec.Fail)
		if f.Sig != e.Failure.Signature {
			f.Sig, f.Count = e.Failure.Signature, 2
		}
		if consumesEscalation {
			// §7.3 Escalation: reset immediately, including when the gate
			// retains the incumbent or the route subsequently fails.
			if !newAsk && !consumesReview {
				v.T++
			}
			v.L, v.ResetN = []contract.VoteEntry{}, value(rec.N)
			f.Esc, f.Idx, f.Seen, f.Hold = new(e.Failure.Signature), e.Failure.Index, nil, e.Hold
			if in.Auto != nil {
				f.Hold = v.T + in.Auto.EscalationHoldTurns
			}
			p.V = nil
		} else {
			f.Seen = &e.Failure
		}
		rec.Fail = &f
	}
	if in.Point == contract.ReasonEscalation {
		p.R, p.V = nil, nil
	}
	if in.SuppressPolicy || rec.Fail.Held(v.T) || !validVote(p.V) || p.R != nil && !p.R.Tier.IsRated() {
		p.V = nil
	}
	rec.Vote = &v
	// §7.3: an unconsumed continuation escalation and review launch leave
	// due alone. An ordinary new ask clears it even if escalation is seen.
	if !override && in.Point != contract.ReasonReview && (in.Point != contract.ReasonEscalation || consumesEscalation) {
		clearDue(&rec)
	}
	if in.Auto != nil {
		p.AutoShadow = in.Auto.Shadow
		p.AutoRecovery = !in.Auto.Shadow && value(rec.Lin).Recover
		if in.Point == contract.ReasonReview {
			p.A = nil
		} else {
			commitAuto(&rec, in, &p, override, consumesEscalation)
		}
		if !in.Auto.Shadow && !in.Auto.Retry && !value(rec.Lin).Recover && p.E != "" && !p.PT {
			selectAuto(&rec, &p, newAsk, override, in.Auto)
		} else if !in.Auto.Shadow {
			p.V = nil
		}
	}
	stageEffort(&rec, &p, in)
	stage(&rec, in.AttemptID, p, value(rec.Lin).C, false, now, in.PendingTTL)
	if supersedesAsk(in.Point) {
		// Staging copied the map. Keep advice already attached to an older
		// rating-only attempt, but do not let it schedule another decision.
		for id, pending := range rec.Pend {
			if pending.Seq == 0 && pending.R != nil && pending.R.Due {
				r := *pending.R
				r.Due = false
				pending.R = &r
				rec.Pend[id] = pending
			}
		}
	}
	if ownsLease(rec, in.AttemptID) && (override || !in.KeepLease && in.Point != contract.ReasonReview) {
		rec.Lease = nil
	}
	bump(&rec)
	return rec, CommitResult{Run: clone(rec.Run)}
}

// Stage with the route: streaming success alone cannot confirm normal completion.
func stageEffort(rec *Record, p *contract.Pending, in CommitInput) {
	if in.EffortTurn != nil && *in.EffortTurn != rec.EffortTurn {
		if p.EffortTurnBefore == nil {
			p.EffortTurnBefore = new(rec.EffortTurn)
		}
		rec.EffortTurn = *in.EffortTurn
	}
	change := in.EffortChange
	if change == nil || value(rec.Lin).Recover || len(rec.EffortChanges) >= contract.MaxEffortMessages {
		return
	}
	if len(rec.EffortChanges) != 0 && rec.EffortChanges[len(rec.EffortChanges)-1].Message.Before >= change.Message.Before {
		return
	}
	rec.EffortChanges = append(slices.Clone(rec.EffortChanges), *change)
}

// Stand-ins keep their originating new-ask or override point at commit.
func supersedesAsk(point contract.Reason) bool {
	switch point {
	case contract.ReasonNewAsk, contract.ReasonLineageReset, contract.ReasonPinModel, contract.ReasonKeyword:
		return true
	default:
		return false
	}
}

func ownsLease(rec Record, attempt string) bool { return rec.Lease != nil && rec.Lease.A == attempt }

func liveLease(rec Record, attempt string, now time.Time) bool {
	return ownsLease(rec, attempt) && rec.Lease.Exp > millis(now)
}

func validVote(v *contract.VoteAdd) bool { return v != nil && v.Add.IsRated() && v.K > 0 }

// Rate releases this attempt's live lease and stages or applies late advice
// according to §7.3. A callback cannot cross a lineage reset or lease expiry.
func Rate(rec Record, in RateInput, now time.Time) (Record, RateResult) {
	if !liveLease(rec, in.AttemptID, now) {
		return rec, RateResult{Stale: true}
	}
	ok := value(rec.Lease.OK) == 1
	rec.Lease = nil
	bump(&rec)
	if in.Rating == nil {
		return rec, RateResult{}
	}
	rating := *in.Rating
	rating.Due = true
	vote := in.Vote
	// §7.3 Late decisions: a review votes only at consumption; an ask
	// uses its original clock, not the current request or decision count.
	if rating.T == nil || rec.Fail.Held(*rating.T) || !rating.Tier.IsRated() || !validVote(vote) {
		vote = nil
	} else {
		vote = &contract.VoteAdd{N: rating.N, Add: vote.Add, K: rating.K}
	}
	if p, exists := rec.Pend[in.AttemptID]; exists && p.Exp > millis(now) {
		p.R, p.V = &rating, vote
		rec.Pend = maps.Clone(rec.Pend)
		rec.Pend[in.AttemptID] = p
		return rec, RateResult{}
	}
	if ok {
		applyRatingVote(&rec, &rating, vote)
		return rec, RateResult{}
	}
	return rec, RateResult{Stale: true}
}

func applyRatingVote(rec *Record, r *contract.Rate, add *contract.VoteAdd) {
	// §7.3 Applying r and v: neither a missing nor an older rating wins.
	if r != nil && (rec.Rate == nil || r.N > rec.Rate.N) {
		rec.Rate = r
	}
	v := value(rec.Vote)
	if !validVote(add) || add.N <= v.ResetN {
		return
	}
	if votes, added := contract.FoldVote(v.L, *add); added {
		v.L = votes
		rec.Vote = &v
	}
}
