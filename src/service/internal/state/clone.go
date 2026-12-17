package state

import (
	"maps"
	"slices"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

// The pure transitions share unchanged fields. The memory adapter detaches
// input/output snapshots so callers cannot mutate the stored record by alias.
func cloneRecord(r Record) Record {
	r.Run = cloneRun(r.Run)
	r.Ver, r.N, r.RD, r.Lin = clone(r.Ver), clone(r.N), clone(r.RD), clone(r.Lin)
	if r.Lin != nil {
		if r.Lin.Origin = clone(r.Lin.Origin); r.Lin.Origin != nil {
			r.Lin.Origin.Own = clone(r.Lin.Origin.Own)
		}
	}
	r.Pin = clonePin(r.Pin)
	if r.Lease = clone(r.Lease); r.Lease != nil {
		r.Lease.OK = clone(r.Lease.OK)
	}
	r.Rate = cloneRate(r.Rate)
	if r.Vote = clone(r.Vote); r.Vote != nil {
		r.Vote.L, r.Vote.Route = slices.Clone(r.Vote.L), clone(r.Vote.Route)
	}
	r.Pend = maps.Clone(r.Pend)
	for id, p := range r.Pend {
		r.Pend[id] = clonePending(p)
	}
	r.EffortChanges = slices.Clone(r.EffortChanges)
	r.Auto, r.Goal, r.Prov, r.Cache = cloneAuto(r.Auto), clone(r.Goal), slices.Clone(r.Prov), maps.Clone(r.Cache)
	r.Output = maps.Clone(r.Output)
	if r.Fail = clone(r.Fail); r.Fail != nil {
		f := r.Fail
		f.Esc, f.Idx, f.Seen = clone(f.Esc), clone(f.Idx), clone(f.Seen)
		if f.Seen != nil {
			f.Seen.Index = clone(f.Seen.Index)
		}
	}
	return r
}

func cloneRun(r *contract.DomainRun) *contract.DomainRun {
	if r = clone(r); r != nil {
		r.Own = clone(r.Own)
	}
	return r
}

func clonePin(p *contract.Pin) *contract.Pin {
	if p = clone(p); p != nil {
		p.Tier, p.Own, p.Proposal = clone(p.Tier), clone(p.Own), clone(p.Proposal)
	}
	return p
}

func clonePending(p contract.Pending) contract.Pending {
	p.EffortTurnBefore = clone(p.EffortTurnBefore)
	p.Tier, p.Own, p.R, p.V = clone(p.Tier), clone(p.Own), cloneRate(p.R), clone(p.V)
	if p.FB = clone(p.FB); p.FB != nil {
		p.FB.Tier, p.FB.Own = clone(p.FB.Tier), clone(p.FB.Own)
	}
	if p.A = clone(p.A); p.A != nil {
		a := p.A
		a.N, a.Demand, a.Headroom, a.DemandCause = clone(a.N), clone(a.Demand), clone(a.Headroom), clone(a.DemandCause)
		a.Accept, a.FB, a.Esc, a.Tmp = clone(a.Accept), clone(a.FB), clone(a.Esc), clone(a.Tmp)
		if a.Change = clone(a.Change); a.Change != nil {
			a.Change.CC = clone(a.Change.CC)
		}
	}
	return p
}

func cloneRate(r *contract.Rate) *contract.Rate {
	r = clone(r)
	if r != nil {
		r.Cont, r.Phase, r.Obs, r.T = clone(r.Cont), clone(r.Phase), clone(r.Obs), clone(r.T)
	}
	return r
}

func cloneAuto(a *contract.AutoState) *contract.AutoState {
	a = clone(a)
	if a != nil {
		a.Demand, a.Headroom, a.DemandCause = clone(a.Demand), clone(a.Headroom), clone(a.DemandCause)
		a.RoutedDemand, a.Seq, a.Act, a.BE, a.Obs = clone(a.RoutedDemand), clone(a.Seq), clone(a.Act), clone(a.BE), clone(a.Obs)
		a.Mode.Value, a.Cat.Value, a.CC.Value, a.CE.Value = clone(a.Mode.Value), clone(a.Cat.Value), clone(a.CC.Value), clone(a.CE.Value)
		a.FB.Value, a.EP.Value, a.Tmp.Value = clone(a.FB.Value), clone(a.EP.Value), clone(a.Tmp.Value)
		if a.Horizon = clone(a.Horizon); a.Horizon != nil {
			a.Horizon.Samples = maps.Clone(a.Horizon.Samples)
			for phase, counts := range a.Horizon.Samples {
				a.Horizon.Samples[phase] = slices.Clone(counts)
			}
		}
		if tmp := a.Tmp.Value; tmp != nil {
			tmp.KW, tmp.Pin = clone(tmp.KW), clone(tmp.Pin)
			if tmp.Pin != nil {
				tmp.Pin.Own = clone(tmp.Pin.Own)
			}
		}
	}
	return a
}
