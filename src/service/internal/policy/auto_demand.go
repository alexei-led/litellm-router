package policy

import "github.com/alexei-led/litellm-model-router/service/internal/contract"

type autoDemand struct {
	raw                              uint8
	headroom, held, canVote, changed bool
	outcome                          string
	clock, cap                       uint64
	vote                             *contract.VoteAdd
	votes                            []contract.VoteEntry
	escalation                       *Escalation
}

func (r autoDemand) discount(bounded, pending bool) float64 {
	if bounded && !pending && !r.headroom && !r.held && r.escalation == nil && r.raw > 0 {
		return .5
	}
	return 0
}

func (a autoPolicy) advance(d Decision, raw uint8, headroom bool) autoDemand {
	r := autoDemand{raw: raw, headroom: headroom, outcome: "same-demand", clock: d.Clock, cap: d.VoteCap, votes: a.vote.L}
	seq := value(a.in.Scope.N)
	canEscalate := false
	switch a.point {
	case contract.ReasonKeyword, contract.ReasonNewAsk, contract.ReasonLineageReset:
		r.clock++
		canEscalate = true
	case contract.ReasonLateRating:
		if late := a.in.Scope.Rate; late != nil {
			seq, r.cap = late.N, late.K
			if late.T == nil {
				r.clock++
				canEscalate = true
			} else {
				r.clock = *late.T
			}
		}
	}
	if f := a.in.Failure; canEscalate && f != nil && f.Signature != "" && f.Index >= 0 {
		idx := uint64(f.Index)
		consumed := value(a.fail.Esc) == f.Signature && a.fail.Idx != nil && *a.fail.Idx == idx
		seen := a.fail.Seen != nil && a.fail.Seen.Signature == f.Signature && a.fail.Seen.Index != nil && *a.fail.Seen.Index == idx
		if !consumed && !seen {
			r.escalation = &Escalation{Failure: contract.FailureSeen{Signature: f.Signature, Index: &idx}, Consumed: true, Hold: r.clock + uint64(a.p.EscalationHoldTurns)} // #nosec G115 -- Catalog policy validation bounds EscalationHoldTurns to [1, MaxInt].
			r.raw = min(raw+1, 3)
			r.votes = nil
			r.outcome = "escalation"
			return r
		}
	}
	r.held = a.fail.Held(r.clock)
	if r.held {
		r.outcome = "hold"
		return r
	}
	late := a.in.Scope.Rate
	r.canVote = a.point != contract.ReasonNoScope && !(a.point == contract.ReasonLateRating && late != nil && late.T != nil)
	if a.advice == nil {
		r.outcome = "no-advice"
		return r
	}
	choice := rank(a.advice.Tier)
	if choice < 0 {
		r.outcome = "uncertain"
		return r
	}
	if r.canVote && seq > a.vote.ResetN && r.cap > 0 {
		r.vote = &contract.VoteAdd{N: seq, Add: a.advice.Tier, K: r.cap}
		r.votes, _ = contract.FoldVote(r.votes, *r.vote)
	} else if a.point == contract.ReasonNoScope {
		r.votes = []contract.VoteEntry{{Tier: a.advice.Tier, N: 1, K: r.cap}}
	}
	incumbent := int(raw)
	if choice > incumbent {
		r.outcome = "upgrade-pending"
		support := mass(*a.advice, incumbent, true)
		if choice-incumbent >= 2 && support >= a.p.JumpConfidence {
			r.outcome = "jump"
		} else if support >= a.p.UpgradeBase && streak(r.votes, incumbent, true) >= a.requiredUpgradeVotes() {
			r.outcome = "upgrade"
		} else {
			return r
		}
		r.raw = uint8(choice) // #nosec G115 -- choice is a nonnegative index in the four-tier array.
	} else if choice < incumbent {
		r.outcome = "downgrade-pending"
		need := a.p.DowngradeVotes
		if a.vote.M == 0 || a.handoff(choice, d.Auto.Advice) {
			need = 1
		}
		for i := choice; i < incumbent; i++ {
			if mass(*a.advice, i, false) >= a.p.DowngradeMass && streak(r.votes, i, false) >= need {
				r.raw, r.outcome = uint8(i), "downgrade" // #nosec G115 -- i is between the nonnegative choice and the uint8 incumbent, exclusive of the latter.
				break
			}
		}
	}
	if r.raw != raw {
		r.changed, r.headroom = true, false
	}
	return r
}

func (a autoPolicy) handoff(choice int, accepted *AutoAdvice) bool {
	if accepted == nil || !accepted.Activity.IsColumn() || a.in.Failure != nil || a.in.Progress || a.openLoop {
		return false
	}
	p := a.advice.P
	if float64([4]contract.Probability{p.Micro, p.Low, p.Medium, p.High}[choice]) < a.p.DowngradeMass {
		return false
	}
	cont := a.advice.Continuation.Value
	return cont != nil && float64(*cont) <= 1-a.p.ContinuationMass || a.downAllowed && accepted.Phase == contract.PhaseReport
}
