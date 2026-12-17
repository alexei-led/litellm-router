package policy

import (
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestBothEnginesLateRating(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		t.Run(string(engine), func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				obs       *uint64
				wantPhase bool
			}{
				{"no review cursor", nil, true},
				{"matching snapshot", new(uint64(2)), true},
				{"request advanced", new(uint64(1)), false},
				{"request shorter than snapshot", new(uint64(3)), false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					in := baseInput(t)
					if engine == contract.RolloutAuto {
						in = autoInput(t)
					}
					in.Turn, in.Point, in.Advice = turn.Continuation, contract.ReasonLateRating, definite(contract.TierHigh)
					in.View.Messages = make([]protocol.Message, 2)
					r := &contract.Rate{Tier: contract.TierLow, Act: contract.ActivityOps, Conf: 1,
						P: contract.TierProbabilities{Low: 1}, Cont: new(contract.Probability(0.5)), Obs: tc.obs,
						Phase: &contract.Phase{Choice: contract.PhaseExecute, P: 1}}
					in.Scope.Rate = r
					var advice *contract.ClassifierRating
					if engine == contract.RolloutAuto {
						advice = newAuto(in, false).advice
					} else {
						decision := startDecision(in, false, engine)
						advice = decision.validAdvice()
					}
					if advice == nil || advice.Tier != r.Tier || advice.Act != r.Act || advice.Conf != r.Conf || advice.P != r.P ||
						!advice.Continuation.Present || value(advice.Continuation.Value) != *r.Cont {
						t.Fatalf("late opinion changed: %+v", advice)
					}
					if advice.Phase.Present != tc.wantPhase || (advice.Phase.Value != nil) != tc.wantPhase ||
						tc.wantPhase && *advice.Phase.Value != *r.Phase {
						t.Errorf("phase %+v, want present = %t", advice.Phase, tc.wantPhase)
					}
				})
			}
		})
	}
}
