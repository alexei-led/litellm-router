package policy

import (
	"os"
	"slices"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestWorkProfileAutoDemand(t *testing.T) {
	data, err := os.ReadFile("../../../../deploy/personal/work.example.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := catalog.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	var allowed []string
	for _, alias := range c.CandidateOrder() {
		m, _ := c.Model(alias)
		allowed = append(allowed, string(m.GatewayModel))
	}
	// A scoped new session has no warm-cache output observation or switch tax.
	for _, mode := range []contract.Mode{contract.ModeCost, contract.ModeBalanced, contract.ModeQuality} {
		for _, activity := range []contract.Activity{contract.ActivityCode, contract.ActivityDebug, contract.ActivityExplore, contract.ActivityPlan, contract.ActivityReview, contract.ActivityOps, contract.ActivityDocs, contract.ActivityUncertain} {
			for i, tier := range tiers() {
				in := Input{Catalog: c, Turn: turn.NewAsk, RequestedModel: "router/auto-" + string(mode), AllowedModels: allowed,
					InputTokens: new(2000), Cost: GatewayCost, View: protocol.TurnView{MaxTokens: 2048, Messages: []protocol.Message{{Role: "user"}}},
					Scope: contract.ScopeSnapshot{N: new(uint64(1)), Auto: &contract.AutoState{Demand: new(uint8(i)), Act: new(string(activity))}}, // #nosec G115 -- Four fixed tiers.
				}
				in.Advice = definite(tier)
				in.Advice.Act = activity
				d := chooseTest(t, in)
				a := newAuto(in, false)
				a.activity = activity
				a.incumbentRoute()
				level := requirement(float64(i), mode)
				candidates := a.candidates(false, true)
				target := targetOf(candidates, level, false, false, true, nil)
				if target == nil || d.Selected == nil || !samePair(*d.Selected, target.route) || d.Auto.Requirement != level {
					t.Fatalf("%s/%s/%s: decision %+v differs from target %+v at %g", mode, activity, tier, d.Selected, target, level)
				}
				alternatives := slices.DeleteFunc(slices.Clone(candidates), func(other autoCandidate) bool { return samePair(other.route, target.route) })
				runnerUp := targetOf(alternatives, level, false, false, true, nil)
				if runnerUp == nil {
					t.Fatalf("%s/%s/%s: missing runner-up", mode, activity, tier)
				}
				t.Logf("%s %s %s %.1f %s@%s %.1f %.8f %s@%s %.1f %.8f", mode, activity, tier, level,
					target.route.Alias, target.route.Effort, *target.capability, target.cost.Move.HorizonUSD,
					runnerUp.route.Alias, runnerUp.route.Effort, *runnerUp.capability, runnerUp.cost.Move.HorizonUSD)
				if mode == contract.ModeCost && activity == contract.ActivityExplore && tier == contract.TierMedium {
					if d.Selected.Alias != "valar-glm-sso" || d.Selected.Effort != contract.EffortHigh {
						t.Errorf("short medium-demand exploration selected %s@%s, want valar-glm-sso@high", d.Selected.Alias, d.Selected.Effort)
					}
				}
			}
		}
	}
}
