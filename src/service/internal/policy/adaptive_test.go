package policy

import (
	"slices"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestAdaptiveEconomicsFingerprint(t *testing.T) {
	const before = "b02648b934f36c4fac2a4a9504c51b9ebb68f99320ac0a0fb4cfeee071cfb972"
	for _, enabled := range []any{nil, false, true} {
		in := autoInput(t, func(doc map[string]any) {
			if enabled != nil {
				doc["policy"] = map[string]any{"adaptiveEconomics": enabled}
			}
		})
		if got := newAuto(in, false).fingerprint(); (got == before) != (enabled != true) {
			t.Fatalf("adaptiveEconomics=%v: fingerprint %s", enabled, got)
		}
	}
}

// With a proposed A, stay is $0.25 per request and the cold return reserve is
// $0.875. B costs $0.25 then $0.03125. Five requests break even exactly.
func adaptiveInput(t *testing.T, n uint32, edits ...func(map[string]any)) Input {
	t.Helper()
	in := autoInput(t, func(doc map[string]any) {
		doc["policy"] = map[string]any{"adaptiveEconomics": true}
		models := doc["models"].(map[string]any)
		a, b := models["a"].(map[string]any), models["b"].(map[string]any)
		a["input"], a["cacheRead"], a["output"] = 5000, 1250, 1250
		b["input"], b["cacheRead"], b["output"], b["capability"] = 1250, 312.5, 0, map[string]any{"low": 1, "high": 3}
		for _, edit := range edits {
			edit(doc)
		}
	})
	in.InputTokens, in.View.MaxTokens, in.Cost = new(100), 100, nil
	in.Scope.Pin.Seq = 10
	in.Scope.Pin.Proposal = &contract.Proposal{N: 10, CE: 1}
	in.Scope.Auto.Horizon = &contract.AutoHorizon{Samples: map[contract.PhaseChoice][]uint32{contract.PhaseProduce: {n}}}
	in.Advice.Phase = contract.Nullable[contract.Phase]{Present: true, Value: &contract.Phase{Choice: contract.PhaseProduce, P: .6}}
	return in
}

func TestAdaptiveRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name           string
		n              uint32
		edit           func(*Input)
		model, outcome string
		stay, move     float64
	}{
		{"loss", 4, nil, "a", "same-route", 1, 1},
		{"break even", 5, nil, "a", "same-route", 1.25, 1.25},
		{"pays", 6, nil, "b", "cheaper", 1.5, .40625},
		{"explicit activity wins", 6, func(i *Input) { i.Advice.Act = contract.ActivityDocs }, "a", "same-route", .75, .75},
		{"phase below threshold", 6, func(i *Input) { i.Advice.Phase.Value.P = .59 }, "a", "same-route", 1.25, 1.25},
		{"no completed sample for phase", 6, func(i *Input) { i.Advice.Phase.Value.Choice = contract.PhaseReport }, "a", "same-route", 1.25, 1.25},
		{"reentry", 4, func(i *Input) { i.Scope.Auto.FB.Value = new(uint64(7)) }, "b", "reentry", 1.25, .375},
		{"pending escalation", 4, func(i *Input) { i.Scope.Auto.EP.Value = new(uint64(9)) }, "b", "escalation", 1.25, .375},
		{"headroom search", 4, func(i *Input) { i.Scope.Auto.Headroom = new(true) }, "b", "escalation", 1.25, .375},
		{"failure hold", 4, func(i *Input) { i.Scope.Fail = &contract.Failure{Hold: 11, Esc: new("ab")} }, "a", "hold", 1.25, .375},
		{"dwell still applies", 6, func(i *Input) { i.Scope.Vote.Dwell = 0 }, "a", "dwell-held", 1.5, .40625},
		{"held winner would lose anyway", 4, func(i *Input) { i.HeldModels = map[string]time.Time{"b": i.Now.Add(time.Minute)} }, "a", "same-route", 1, 1},
		{"necessary upgrade", 4, func(i *Input) { i.Advice = definite(contract.TierHigh) }, "b", "upgrade", 1.25, .375},
		{"escalation", 4, func(i *Input) { i.Failure = &turn.Failure{Signature: "ab", Index: 1} }, "b", "escalation", 1.25, .375},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := adaptiveInput(t, tc.n)
			if tc.edit != nil {
				tc.edit(&in)
			}
			d := chooseTest(t, in)
			if string(value(d.Selected).Model) != tc.model || d.Outcome != tc.outcome || d.Reason == contract.ReasonHold ||
				d.Estimate == nil || d.Estimate.Cost.Stay.HorizonUSD != tc.stay || d.Estimate.Cost.Move.HorizonUSD != tc.move {
				t.Fatalf("selected %+v, outcome %s (%s), estimate %+v", d.Selected, d.Outcome, d.Reason, d.Estimate)
			}
		})
	}
}

func TestAdaptiveEconomicsExclusions(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"omitted", func(d map[string]any) { delete(d, "policy") }},
		{"false", func(d map[string]any) { d["policy"] = map[string]any{"adaptiveEconomics": false} }},
		{"shadow", func(d map[string]any) { d["rollout"].(map[string]any)["state"] = "shadow" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := chooseTest(t, adaptiveInput(t, 4, tc.edit))
			assertRoute(t, d, "b", "low", "cheaper")
			if d.Estimate.Cost.Stay.HorizonUSD != 1.25 {
				t.Fatal("unexpected learned horizon")
			}
		})
	}
	in := adaptiveInput(t, 2, func(d map[string]any) {
		m := d["models"].(map[string]any)["b"].(map[string]any)
		m["billing"], m["account"] = "plan", "included"
	})
	assertRoute(t, chooseTest(t, in), "b", "low", "prefer-plan")
	in = adaptiveInput(t, 4)
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Minute)}
	if d := chooseTest(t, in); d.Reason != contract.ReasonHold || value(d.Selected).Model != "b" {
		t.Fatalf("held incumbent: %+v", d)
	}
}

func TestAdaptiveEffortAlternative(t *testing.T) {
	in := adaptiveInput(t, 4, func(doc map[string]any) {
		models := doc["models"].(map[string]any)
		delete(doc, "fallbacks")
		a := models["a"].(map[string]any)
		a["provider"], a["domain"] = "anthropic", "p"
		a["outputScale"] = map[string]any{"medium": 1, "high": 1, "xhigh": 2}
	})
	in.Scope.Pin.P, in.Scope.Pin.E = "anthropic", "xhigh"
	in.Scope.Cache = map[string]contract.CacheObservation{
		"anthropic/a//medium":      {Reads: 100, At: 1000000},
		"anthropic/a//xhigh":       {Reads: 100, At: 1000000},
		"anthropic/a//per-message": {Reads: 100, At: 1000000},
	}
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "cheaper")
	if c := d.Estimate.Cost; c.Stay.HorizonUSD != 1.5 || c.Move.HorizonUSD != 1 {
		t.Fatalf("wrong effort volume: %+v", c)
	}

	// A nominally adequate effort that still replays low cannot win the comparison.
	in.Scope.Auto.RoutedDemand = new(2.0)
	in.ReplayEffort = func(_ Input, d Decision) contract.Effort {
		if d.Selected.Model == "a" {
			return contract.EffortLow
		}
		return ""
	}
	assertRoute(t, chooseTest(t, in), "b", "low", "downgrade")
}

func TestAutoDomainChangeUsesMovePrice(t *testing.T) {
	for _, tc := range []struct {
		name, domain string
		adaptive     bool
		price        int
		want         contract.CatalogName
	}{
		{"unchanged proposal", "p", true, 30000, "a"},
		{"changed over cap", "old", true, 30000, "b"},
		{"changed below cap but pricier", "old", true, 15000, "b"},
		{"ordinary ranking", "old", false, 15000, "b"},
		{"changed and affordable", "old", true, 5000, "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(doc map[string]any) {
				doc["policy"] = map[string]any{"adaptiveEconomics": tc.adaptive, "downgradeHorizonTurns": 1}
				doc["cache"] = map[string]string{"mode": "automatic", "effortScope": "shared"}
				models := doc["models"].(map[string]any)
				models["a"].(map[string]any)["input"] = tc.price
				models["b"].(map[string]any)["input"] = 10000
			})
			in.Cost, in.InputTokens = GatewayCost, new(100)
			in.Scope.Pin.Proposal = &contract.Proposal{N: 10, CE: 1}
			in.Scope.Pin.D = tc.domain
			d := chooseTest(t, in)
			if d.Selected == nil || d.Selected.Model != tc.want {
				t.Fatalf("got %+v, want %s", d.Selected, tc.want)
			}
			if tc.domain == "old" && !d.Estimate.Cost.Move.ColdWriteKnown {
				t.Fatalf("replacement borrowed the proposed stay: %+v", d.Estimate.Cost)
			}
			if tc.price == 30000 && tc.domain == "old" {
				in.AllowedModels = []string{"a"}
				d = chooseTest(t, in)
				if d.Selected != nil || d.Reason != contract.ReasonGateRejected || d.Estimate.Cost.Move.ColdWriteUSD != 3 {
					t.Fatalf("expected the $3 write to exceed the $2 cap: %+v", d)
				}
			}
		})
	}
}

func TestAdaptiveCashCap(t *testing.T) {
	for _, tc := range []struct {
		cap    float64
		model  contract.CatalogName
		effort contract.Effort
	}{{1, "a", "medium"}, {.5, "b", "low"}} {
		in := adaptiveInput(t, 4, func(doc map[string]any) {
			doc["policy"].(map[string]any)["cashCapUsd"] = tc.cap
			doc["models"].(map[string]any)["b"].(map[string]any)["output"] = 2187.5
		})
		in.Scope.Pin.E = "low"
		in.Scope.Auto.RoutedDemand = new(0.0)
		assertRoute(t, chooseTest(t, in), tc.model, tc.effort, "upgrade")
	}
}

func TestAdaptiveUnknownPrices(t *testing.T) {
	// The proposed stay is representable but the cold input calculation overflows.
	in := adaptiveInput(t, 6, func(doc map[string]any) {
		doc["models"].(map[string]any)["a"].(map[string]any)["input"] = 1e307
	})
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "same-route")
	if d.Reason != contract.ReasonCostUnknown || !d.Estimate.Cost.Known || d.Estimate.Cost.Move.HorizonUSD != 1.5 {
		t.Fatalf("cold-only unknown changed the arms: %+v", d)
	}

	// An unknown local effort does not veto a priced upgrade.
	in = adaptiveInput(t, 4, func(doc map[string]any) { delete(doc["models"].(map[string]any)["a"].(map[string]any), "output") })
	in.Scope.Pin.E = "low"
	in.Scope.Auto.RoutedDemand = new(0.0)
	d = chooseTest(t, in)
	assertRoute(t, d, "b", "low", "upgrade")
	if d.Reason != contract.ReasonCostUnknown || d.Estimate.Cost.Stay.Known {
		t.Fatalf("missing price not recorded: %+v", d)
	}
}

func TestAdaptivePhaseMedian(t *testing.T) {
	for _, tc := range []struct {
		samples []uint32
		want    uint32
	}{
		{[]uint32{6, 1000, 4}, 6},
		{[]uint32{7, 4, 2, 8}, 4},
		{[]uint32{^uint32(0)}, ^uint32(0)},
	} {
		in := adaptiveInput(t, 1)
		in.Scope.Auto.Horizon.Samples[contract.PhaseProduce] = slices.Clone(tc.samples)
		in.Scope.Auto.Horizon.Samples[contract.PhaseReason] = []uint32{99}
		d := chooseTest(t, in)
		if d.Estimate.Cost.Stay.HorizonUSD != .25*float64(tc.want) || !slices.Equal(in.Scope.Auto.Horizon.Samples[contract.PhaseProduce], tc.samples) {
			t.Fatalf("median of %v: arms %+v, history %+v", tc.samples, d.Estimate.Cost, in.Scope.Auto.Horizon)
		}
	}
}

func TestAdaptiveHorizonDoesNotChangeDowngradeTax(t *testing.T) {
	in := adaptiveInput(t, 6, func(doc map[string]any) {
		doc["policy"].(map[string]any)["downgradeHorizonTurns"] = 1
		doc["models"].(map[string]any)["b"].(map[string]any)["input"] = 1562.5
	})
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "economics-pending")
	if d.Estimate.TaxUSD != .0625 || d.Estimate.Cost.Move.HorizonUSD != .46875 {
		t.Fatalf("unexpected estimate: %+v", d.Estimate)
	}
}

func TestAdaptiveReserveSkipsQualifiedPlanPool(t *testing.T) {
	// In balanced mode both credit groups clear the gap over the plan. Even
	// though the winner is a credit, the plan qualifies and excludes the reserve.
	in := adaptiveInput(t, 4, func(doc map[string]any) {
		models := doc["models"].(map[string]any)
		models["a"].(map[string]any)["capability"] = map[string]any{"medium": 3}
		models["b"].(map[string]any)["capability"] = map[string]any{"low": 3}
		plan := models["stand"].(map[string]any)
		plan["billing"], plan["capability"] = "plan", map[string]any{"low": 2}
	})
	in.Scope.Auto.Demand, in.Scope.Auto.RoutedDemand = new(uint8(2)), new(2.0)
	in.Advice.Tier, in.Advice.P = contract.TierMedium, contract.TierProbabilities{Medium: 1}
	assertRoute(t, chooseTest(t, in), "a", "medium", "same-route")
	in.AllowedModels = append(in.AllowedModels, "stand")
	assertRoute(t, chooseTest(t, in), "b", "low", "cheaper")
}
