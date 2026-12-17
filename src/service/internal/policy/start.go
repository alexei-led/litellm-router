package policy

import (
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func startDecision(in Input, pinned bool, engine contract.RolloutEngine) table {
	t := table{
		in: in, mode: in.Catalog.ModeForRequest(in.RequestedModel, in.Mode), point: in.Point,
		vote: value(in.Scope.Vote), fail: value(in.Scope.Fail),
		openLoop: in.Turn != turn.NewAsk && (in.Turn == turn.Continuation || pinned),
	}
	if engine == contract.RolloutAuto {
		t.p = in.Catalog.Policy()
	} else {
		t.p = in.Catalog.TablePolicy(t.mode)
	}
	if t.point == "" {
		t.point = contract.ReasonPinned
		if in.Turn == turn.NewAsk && (engine == contract.RolloutTable || !pinned) {
			t.point = contract.ReasonNewAsk
		}
	}
	switch t.point {
	case contract.ReasonNewAsk, contract.ReasonLineageReset, contract.ReasonNoScope:
		t.openLoop = false
	}
	minDwell := uint64(t.p.MinDwellRequests) // #nosec G115 -- Catalog validation enforces a non-negative int for all modes.
	t.downAllowed = !in.Progress && in.CompletedSince && t.vote.Dwell >= minDwell
	if r := in.Scope.Rate; t.point == contract.ReasonLateRating && r != nil {
		advice := contract.ClassifierRating{Tier: r.Tier, Act: r.Act, Conf: r.Conf, P: r.P,
			Continuation: contract.Nullable[contract.Probability]{Present: r.Cont != nil, Value: r.Cont}}
		if r.Phase != nil && r.MatchesSnapshot(uint64(len(in.View.Messages))) {
			advice.Phase = contract.Nullable[contract.Phase]{Present: true, Value: r.Phase}
		}
		t.in.Advice = &advice
	}
	return t
}

// A repair pin constrains the open loop but does not supply a measured
// effort or stay price for a genuine new ask.
func (t table) pricedStay() Selection {
	stay := t.current
	if t.hasPin && stay.Effort == "" {
		stay.Alias = ""
	}
	return stay
}

func (t *table) validAdvice() *contract.ClassifierRating {
	if advice := t.in.Advice; advice != nil && advice.Validate() == nil {
		return advice
	}
	return nil
}
