package state

import (
	"maps"
	"math"
	"slices"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func present[T any](v *T) contract.Nullable[T] { return contract.Nullable[T]{Present: true, Value: v} }

func initialAuto(rec Record, in *AutoCommitInput) contract.AutoState {
	return contract.AutoState{
		Demand: new(in.BaselineDemand), Headroom: new(false), DemandCause: new(contract.DemandClassifier),
		RoutedDemand: new(float64(in.BaselineDemand)), Seq: new(uint64(0)),
		Mode: present[contract.Mode](nil), Cat: present[string](nil), CC: present[contract.ChangeCause](nil),
		CE: present[contract.AutoChangeEvidence](nil), Act: value(rec.Auto).Act, BE: new(false),
		FB: present[uint64](nil), EP: present[uint64](nil), Obs: new(value(rec.Pin).Seq),
		Tmp: present[contract.AutoTemporary](nil),
	}
}

// Begin counts distinct demand even when selection conflicts or service fails.
func advanceHorizon(h contract.AutoHorizon, newAsk, enabled bool) *contract.AutoHorizon {
	if !enabled {
		return nil
	}
	if h.Active != "" {
		if newAsk {
			h.Samples = maps.Clone(h.Samples)
			counts := h.Samples[h.Active]
			if len(counts) == contract.MaxPhaseSamples {
				counts = counts[1:]
			}
			h.Samples[h.Active] = append(slices.Clone(counts), h.Count)
			h.Active, h.Count = "", 0
		} else if h.Count < math.MaxUint32 {
			h.Count++
		}
	}
	return &h
}

func observeToolActivity(a *contract.AutoState, activity contract.Activity) {
	switch activity {
	case contract.ActivityCode, contract.ActivityDocs:
		if a.BE != nil {
			a.BE = new(false)
		}
	case contract.ActivityOps:
	default:
		return
	}
	a.Act = new(string(activity))
}

// temporaryRoute gets the latest route for the current override only. Retries
// can reuse an unsettled selection; continuations use a confirmed temporary pin.
func temporaryRoute(rec Record, in BeginInput, retry bool) (contract.Pending, bool, bool) {
	tmp := rec.Auto.Tmp.Value
	eligible := in.Auto.TemporaryEligible
	if eligible == nil {
		return contract.Pending{}, false, false
	}
	if retry {
		p, ok := findPending(rec.Pend, in.AttemptID, in.Lineage.C, tmp)
		if ok && (in.ConflictRetry || tmp.Pin == nil || p.Seq > tmp.Pin.Seq) {
			if eligible(rec, p) {
				return p, true, true
			}
			if !in.ConflictRetry {
				return contract.Pending{}, false, false
			}
		}
	}
	if p := tmp.Pin; p != nil {
		route := contract.Pending{M: p.M, E: p.E, D: p.D, P: p.P, Own: p.Own, Tier: &tmp.Tier, A: &contract.AutoPending{Tmp: &tmp.N}}
		return route, eligible(rec, route), false
	}
	return contract.Pending{}, false, false
}

func autoOverride(in CommitInput) bool {
	return in.Auto != nil && (in.Auto.Temporary != nil || in.Point == contract.ReasonTmpRefit ||
		in.Point == contract.ReasonKeyword || in.Point == contract.ReasonPinModel)
}

func commitAuto(rec *Record, in CommitInput, p *contract.Pending, override, consumed bool) {
	opts := in.Auto
	if !value(rec.Lin).Recover {
		markAuto(rec, opts.Shadow) // An explicit override can commit without a lease or a staged pin.
	}
	a := value(rec.Auto)
	if a.Demand == nil {
		a = initialAuto(*rec, opts)
		if opts.IncumbentCapability != nil {
			a.RoutedDemand = opts.IncumbentCapability
		}
	}
	if advice := opts.Advice; advice != nil && (!override || opts.Temporary != nil && opts.Temporary.KW != nil) {
		if advice.Activity.IsColumn() {
			a.Act = new(string(advice.Activity))
		}
		a.BE = new(advice.Activity.IsColumn() && advice.Phase == contract.PhaseExecute &&
			(in.Point != contract.ReasonLateRating || rec.Rate.MatchesSnapshot(value(rec.Lin).C)))
	}
	if !override && in.Point == contract.ReasonLateRating {
		observeToolActivity(&a, opts.ToolActivity)
	}
	n := value(rec.N)
	switch {
	case opts.Temporary != nil:
		tmp := *opts.Temporary
		tmp.N, tmp.Pin = n, nil
		a.Tmp = present(&tmp)
		p.A = temporaryPayload(&tmp, opts.Shadow)
	case override:
		p.A = temporaryPayload(a.Tmp.Value, opts.Shadow)
	default:
		if p.A != nil {
			staged := *p.A
			p.A = &staged
		}
		if consumed {
			a.Demand = new(min(value(a.Demand)+1, 3))
			a.Headroom, a.DemandCause, a.Seq = new(opts.EscalationSelection == AutoExhausted), new(contract.DemandEscalation), new(n)
			a.EP = present[uint64](nil)
			if p.A != nil {
				p.A.N, p.A.Demand, p.A.Headroom, p.A.DemandCause = nil, nil, nil, nil
			}
		}
		// A retry can select a stronger route without consuming another failure.
		// An ordinary demand update instead supersedes escalation at selection.
		if consumed || (value(a.Headroom) || a.EP.Value != nil) && value(p.A).N == nil {
			switch opts.EscalationSelection {
			case AutoStronger:
				a.EP = present(new(n))
				if value(a.Headroom) {
					a.Headroom, a.Seq = new(false), new(n)
				}
				if p.A == nil {
					p.A = &contract.AutoPending{}
				}
				p.A.Esc = new(n)
			case AutoExhausted:
				a.EP = present[uint64](nil)
				if !value(a.Headroom) {
					a.Headroom, a.Seq = new(true), new(n)
				}
				if p.A != nil {
					p.A.Esc = nil
				}
			}
		}
		if p.A != nil {
			if c := p.A.Change; c != nil {
				if old := a.CE.Value; old == nil || old.Mode != c.Mode || old.Cat != c.Cat {
					a.CE = present(&contract.AutoChangeEvidence{N: n, Mode: c.Mode, Cat: c.Cat})
				}
				change := *c
				change.CE = a.CE.Value.N
				p.A.Change = &change
			}
			if *p.A == (contract.AutoPending{}) {
				p.A = nil
			}
		}
	}
	rec.Auto = &a
}

func temporaryPayload(tmp *contract.AutoTemporary, shadow bool) *contract.AutoPending {
	if tmp == nil || shadow {
		return nil
	}
	return &contract.AutoPending{Tmp: &tmp.N}
}

func sameSequence(a, b *uint64) bool { return a != nil && b != nil && *a == *b }

func freshAutoFailure(f *contract.Failure, repeat *contract.FailureSeen) bool {
	if repeat == nil || repeat.Signature == "" || repeat.Index == nil {
		return false
	}
	return f == nil || (repeat.Signature != value(f.Esc) || !sameSequence(repeat.Index, f.Idx)) &&
		(f.Seen == nil || repeat.Signature != f.Seen.Signature || !sameSequence(repeat.Index, f.Seen.Index))
}

// markAuto identifies the engine before a staged route can settle. Demand
// still waits for a policy decision, and measured Table history is not an ask.
func markAuto(rec *Record, shadow bool) {
	if rec.Auto != nil {
		return
	}
	rec.Auto = &contract.AutoState{}
	if !shadow && value(rec.Vote).M != 0 {
		v := *rec.Vote
		v.M = 0
		rec.Vote = &v
	}
}

// selectAuto applies only the selected route. A review launch or override
// counts as a request but does not replace the automatic proposal fence.
func selectAuto(rec *Record, p *contract.Pending, newAsk, override bool, opts *AutoCommitInput) {
	a := rec.Auto
	n := value(rec.N)
	if a == nil {
		return
	}
	s := p.A
	if !override {
		applyAutoDemand(a, s) // The raw demand clock is independent of pin.seq.
	}
	if n < value(rec.Pin).Seq {
		return
	}
	countSelection(rec, *p, override)
	// A deferred effort cannot be acknowledged, but the eligible ask still votes.
	if newAsk && !override {
		if phase := value(opts.Advice).Phase; opts.AdaptiveEconomics && phase.IsValid() && phase != contract.PhaseUncertain {
			samples := value(a.Horizon).Samples
			if samples == nil {
				samples = make(map[contract.PhaseChoice][]uint32)
			}
			a.Horizon = &contract.AutoHorizon{Active: phase, Count: 1, Samples: samples}
		}
		rec.Vote.M = 1
		applyRatingVote(rec, nil, p.V)
		p.V = nil // A later Rate may still stage a success-gated vote.
	}
	if override || s == nil || s.Change == nil {
		return
	}
	rec.Pin = &contract.Pin{M: p.M, E: p.E, D: p.D, P: p.P, Own: p.Own, Tier: p.Tier, Seq: n,
		Proposal: &contract.Proposal{N: n, CE: s.Change.CE}}
	acknowledgeAuto(a, s)
}

func countPinnedSelection(rec *Record, p contract.Pending, in CommitInput) bool {
	if p.Seq == 0 || p.PT || p.E == "" || p.AutoShadow || p.AutoRecovery {
		return false
	}
	override := value(p.A).Tmp != nil
	countAsk := in.CountAsk && !override
	if !in.CountDwell && !countAsk {
		return false
	}
	markAuto(rec, false)
	if in.CountDwell {
		countSelection(rec, p, override)
	}
	if countAsk {
		v := *rec.Vote
		v.M = 1
		rec.Vote = &v
	}
	return true
}

func countSelection(rec *Record, p contract.Pending, override bool) {
	v := value(rec.Vote)
	pair := contract.VoteRoute{Model: p.M, Effort: string(p.E)}
	if !override && (v.Route == nil || *v.Route != pair) {
		v.Route, v.From, v.Dwell = &pair, value(rec.Lin).C, 0
	} else if v.Route != nil {
		v.Dwell++
	}
	rec.Vote = &v
}

func applyAutoDemand(a *contract.AutoState, p *contract.AutoPending) {
	if p != nil && p.N != nil && *p.N > value(a.Seq) {
		a.Seq, a.Demand, a.Headroom, a.DemandCause = p.N, p.Demand, p.Headroom, p.DemandCause
		if !value(p.Headroom) {
			a.EP = present[uint64](nil)
		}
	}
}

func matchesAutoChange(a *contract.AutoState, s *contract.AutoPending) bool {
	return s != nil && s.Change != nil && a.CE.Value != nil && a.CE.Value.N == s.Change.CE
}

func acknowledgeAuto(a *contract.AutoState, s *contract.AutoPending) {
	if !matchesAutoChange(a, s) {
		return
	}
	if s.Accept != nil {
		a.RoutedDemand = s.Accept
	}
	c := s.Change
	a.Mode, a.Cat, a.CC = present(&c.Mode), present(&c.Cat), present(c.CC)
	clearAutoMarkers(a, s)
}

func clearAutoMarkers(a *contract.AutoState, s *contract.AutoPending) {
	if sameSequence(s.FB, a.FB.Value) {
		a.FB = present[uint64](nil)
	}
	if sameSequence(s.Esc, a.EP.Value) {
		a.EP = present[uint64](nil)
	}
}
