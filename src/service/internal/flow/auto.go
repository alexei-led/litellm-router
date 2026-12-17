package flow

import (
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func autoBegin(in policy.Input, prefixes []string) state.AutoBeginInput {
	facts := policy.PrepareAutoBegin(in)
	return state.AutoBeginInput{
		AdaptiveEconomics: in.Catalog.Policy().AdaptiveEconomics,
		ExplicitTierPin:   facts.ExplicitTierPin,
		Keyword:           facts.Keyword,
		TemporaryEligible: func(rec state.Record, pending contract.Pending) bool {
			checked := in
			checked.Scope = rec
			if rec.Lin != nil && rec.Lin.NA {
				checked.Turn = turn.NewAsk
			}
			return policy.PrepareAutoBegin(checked).TemporaryEligible(pending)
		},
		ToolActivity: func(rec state.Record) contract.Activity {
			checked := in
			checked.Scope = rec
			checked.Auto.ObservationStart = observationStart(checked, prefixes)
			return policy.PrepareAutoBegin(checked).ToolActivity
		},
	}
}

func observationStart(in policy.Input, prefixes []string) int {
	v := in.View
	start := 0
	if r := in.Scope.Rate; r != nil && r.Obs != nil && (!r.Due || in.Point == contract.ReasonLateRating) {
		start = int(min(*r.Obs, uint64(len(v.Messages)))) // #nosec G115 -- min caps the value at a slice length, which fits in int.
	}
	for n := len(v.Messages); n > start; {
		v.Messages = v.Messages[:n]
		if turn.Classify(v, prefixes) == turn.NewAsk {
			return n
		}
		n--
		for n > start && v.Messages[n].Role == "system" {
			n--
		}
	}
	return start
}

func stageAuto(commit *state.CommitInput, a *policy.AutoDecision, shadow, deferred bool) {
	commit.Auto = &state.AutoCommitInput{
		Shadow:         shadow,
		BaselineDemand: a.BaselineDemand, IncumbentCapability: a.IncumbentCapability,
		ToolActivity: a.ToolActivity, Temporary: a.Temporary,
		EscalationSelection: state.AutoEscalationSelection(a.EscalationSelection),
		EscalationHoldTurns: a.EscalationHoldTurns,
	}
	if advice := a.Advice; advice != nil {
		commit.Auto.Advice = &state.AutoAdvice{Activity: advice.Activity, Phase: advice.Phase}
	}
	commit.Pending.A = a.Pending
	if shadow || deferred {
		// Demand evidence is independent of whether the proposed pair served.
		if p := a.Pending; p != nil {
			commit.Pending.A = &contract.AutoPending{N: p.N, Demand: p.Demand, Headroom: p.Headroom, DemandCause: p.DemandCause}
			if deferred {
				commit.Pending.A.Tmp = p.Tmp
			}
		}
		if commit.Auto.EscalationSelection == state.AutoStronger {
			commit.Auto.EscalationSelection = state.AutoExhausted
		}
	}
}
