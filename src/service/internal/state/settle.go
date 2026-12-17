package state

import (
	"maps"
	"slices"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

const (
	cacheLimit      = 4
	provenanceLimit = 32
)

// Settle applies a terminal outcome to a live pending entry (§7.3). Unknown
// or expired attempts don't change state. Failure keeps the pending entry
// for same-lineage retries but may invalidate an unconfirmed Auto pin.
func Settle(rec Record, in SettleInput, now time.Time) (Record, SettleResult) {
	p, exists := rec.Pend[in.AttemptID]
	if !exists || p.Exp <= millis(now) {
		return rec, SettleResult{}
	}
	switch in.Kind {
	case contract.OutcomeFailure:
		if !invalidateProposal(&rec, p) {
			return rec, SettleResult{}
		}
		bump(&rec)
		return rec, SettleResult{Applied: true}
	case contract.OutcomeApplyRejected:
		invalidateProposal(&rec, p)
		// Once a newer route can have replayed a control, removing it would
		// rewrite the provider's prefix. Discard only the latest rejected stage.
		if p.Seq == value(rec.N) {
			if p.EffortTurnBefore != nil {
				rec.EffortTurn = *p.EffortTurnBefore
			}
			if last := len(rec.EffortChanges) - 1; last >= 0 && rec.EffortChanges[last].Attempt == in.AttemptID {
				rec.EffortChanges = slices.Clone(rec.EffortChanges[:last])
			}
		}
		// §7.3: rejection drops staged effects and releases its own lease.
		if ownsLease(rec, in.AttemptID) {
			rec.Lease = nil
		}
	case contract.OutcomeSuccess:
		applyRatingVote(&rec, p.R, p.V)
		if ownsLease(rec, in.AttemptID) {
			l := *rec.Lease
			l.OK = new(uint8(1))
			rec.Lease = &l
		}
		if p.Seq != 0 {
			observeSuccess(&rec, p, in, now)
		}
	default:
		return rec, SettleResult{}
	}
	rec.Pend = maps.Clone(rec.Pend)
	delete(rec.Pend, in.AttemptID)
	bump(&rec)
	return rec, SettleResult{Applied: true}
}

// A continuation (including a retry that copied p.A) does not own the
// proposal. A success clears the marker even when the sequence is unchanged.
func invalidateProposal(rec *Record, p contract.Pending) bool {
	s := p.A
	fence := value(rec.Pin).Proposal
	if fence == nil || s == nil || s.Change == nil || fence.N != p.Seq || fence.CE != s.Change.CE {
		return false
	}
	rec.Pin = nil
	// Reopen only the reentry or escalation this selection acknowledged.
	if rec.Auto != nil {
		a := *rec.Auto
		if value(s.FB) > value(a.FB.Value) {
			a.FB = present(s.FB)
		}
		// A later demand or failure can supersede the escalation without
		// replacing the pin (for example when no candidate is eligible).
		if value(a.Seq) <= p.Seq && value(s.Esc) > value(a.EP.Value) {
			a.EP = present(s.Esc)
		}
		rec.Auto = &a
	}
	return true
}

func observeSuccess(rec *Record, p contract.Pending, in SettleInput, now time.Time) {
	served := in.Served
	if served != nil {
		// A reload must not relabel the group that was selected before it.
		identity := *served
		switch {
		case p.M == served.Model && p.P != "":
			identity.Known, identity.Domain, identity.Provider, identity.Own = true, p.D, p.P, p.Own
		case p.FB != nil && p.FB.M == served.Model && p.FB.P != "":
			identity.Known, identity.Domain, identity.Provider, identity.Own = true, p.D, p.FB.P, p.FB.Own
		}
		if identity.Provider != served.Provider {
			// The lookup used the reloaded provider's cache configuration, not the staged one.
			identity.CacheIdentity = ""
		}
		served, in.Served = &identity, &identity
		if rec.Run != nil && rec.Run.Seq == p.Seq {
			run := *rec.Run
			run.Own = served.Own
			rec.Run = &run
		}
	}
	measured := served != nil && served.Known && measuredUsage(in.Usage)
	v := value(rec.Vote)
	auto := rec.Auto != nil && rec.Auto.Demand != nil
	// The first lease already identifies Auto, even before Commit sets demand.
	// Null effort identifies a staged recovery route. Its classification
	// must survive an extending ask that changes the scope's engine marker.
	learnOnSuccess := !p.AutoRecovery && (rec.Auto == nil || p.E == "" || p.AutoShadow)
	if measured && learnOnSuccess && v.M == 0 {
		v.M = 1
		rec.Vote = &v
	}
	if auto && served != nil && p.Seq >= value(rec.Auto.Obs) {
		a := *rec.Auto
		a.Obs = new(p.Seq)
		rec.Auto = &a
		observeRoute(rec, p, in, now, measured && p.E != "")
	}
	if p.E == "" {
		if served != nil && (rec.Pin == nil || p.Seq >= rec.Pin.Seq) {
			rec.Pin = &contract.Pin{M: served.Model, D: served.Domain, P: served.Provider, Own: served.Own, Seq: p.Seq}
			if !auto {
				observeRoute(rec, p, in, now, false)
			}
		}
		return
	}
	if auto {
		a := *rec.Auto
		if p.AutoShadow {
			// Shadow routes serve the alias and still learn demand on success.
			applyAutoDemand(&a, p.A)
		}
		if tag := value(p.A).Tmp; tag != nil {
			if tmp := a.Tmp.Value; tmp != nil && *tag == tmp.N && served != nil && p.Seq >= value(tmp.Pin).Seq {
				next := *tmp
				next.Pin = &contract.TemporaryPin{M: served.Model, E: p.E, D: served.Domain, P: served.Provider, Own: served.Own, Seq: p.Seq}
				a.Tmp = present(&next)
			}
			rec.Auto = &a
			return
		}
		if served != nil && p.Seq >= value(rec.Pin).Seq {
			if served.Model != p.M {
				a.FB = present(new(p.Seq))
			} else if served.Known && !p.AutoShadow && !p.AutoRecovery && !p.PT && matchesAutoChange(&a, p.A) {
				// A failed selection can reopen its markers before an exact
				// retry confirms it. Never replay acceptance or change state.
				clearAutoMarkers(&a, p.A)
			}
		}
		rec.Auto = &a
	}
	if served == nil || rec.Pin != nil && p.Seq < rec.Pin.Seq {
		return
	}

	// Live Auto already counted this request. Only a different served
	// pair (for example a fallback) restarts its dwell.
	pair := contract.VoteRoute{Model: served.Model, Effort: string(p.E)}
	if learnOnSuccess || !p.PT {
		if v.Route == nil || *v.Route != pair {
			v.Route, v.From, v.Dwell = &pair, p.C, 0
		} else if learnOnSuccess {
			v.Dwell++
		}
		rec.Vote = &v
	}

	// §7.3: use the real served route, retaining a tier only from a
	// decision-time pair match. The one-hop fallback keeps the effort.
	var tier *contract.Tier
	if pair.Model == p.M {
		tier = p.Tier
	} else if fb := p.FB; fb != nil && fb.M == pair.Model && fb.E == p.E {
		tier = fb.Tier
	}
	rec.Pin = &contract.Pin{M: pair.Model, E: p.E, D: served.Domain, P: served.Provider, Own: served.Own, Seq: p.Seq, Tier: tier}
	if !auto {
		observeRoute(rec, p, in, now, measured)
	}
}

func observeRoute(rec *Record, p contract.Pending, in SettleInput, now time.Time, measured bool) {
	served := in.Served
	// §7.4: the response is the assistant at the next zero-based ordinal.
	if in.OutputFingerprint != nil && served.Provider != "" && served.Domain != "" {
		start := max(0, len(rec.Prov)+1-provenanceLimit)
		prov := make([]contract.Provenance, 0, len(rec.Prov)-start+1)
		prov = append(prov, rec.Prov[start:]...)
		rec.Prov = append(prov, contract.Provenance{Ordinal: p.C, Provider: served.Provider, Domain: served.Domain, Fingerprint: *in.OutputFingerprint})
	}
	// Passthrough none may be a synthesized default rather than a known effort.
	// Replay proves the applied effort only for the staged primary or fallback.
	staged := served.Model == p.M || p.FB != nil && served.Model == p.FB.M
	if measured && served.Provider != "" && served.Model != "" && p.E != "" &&
		!(p.PT && p.E == contract.StateEffort(contract.EffortNone)) && (!p.EffortBeta || staged) {
		key := contract.OutputIdentity(served.Provider, served.Model, string(p.E))
		rec.Output = putLimited(rec.Output, key, contract.OutputObservation{At: millis(now), Out: uint64(in.Usage.Output)}, cacheLimit, func(o contract.OutputObservation) uint64 { return o.At }) // #nosec G115 -- measuredUsage validates nonnegative usage.
	}
	// Retain the legacy output counter with the cache observation.
	if measured && served.CacheIdentity != "" {
		u := in.Usage
		observation := contract.CacheObservation{At: millis(now), Reads: uint64(u.CacheRead), In: uint64(u.Input), Out: uint64(u.Output)} // #nosec G115 -- measuredUsage checked that all recorded counters are nonnegative.
		rec.Cache = putLimited(rec.Cache, served.CacheIdentity, observation, cacheLimit, func(c contract.CacheObservation) uint64 { return c.At })
	}
}

func measuredUsage(u *contract.Usage) bool {
	return u != nil && u.Input >= 0 && u.Output >= 0 && u.CacheRead >= 0 && u.CacheWrite >= 0 &&
		(u.Input > 0 || u.CacheRead > 0 || u.CacheWrite > 0)
}
