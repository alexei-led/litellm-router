package policy

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func outputEstimateForTest(in CostInput, s Selection, prior float64, stay Selection, stayOut float64) float64 {
	m, ok := in.Catalog.Model(s.Alias)
	source, hasStay := in.Catalog.Model(stay.Alias)
	return outputEstimate(in, s, m, ok, volumeOf(prior), stay, source, hasStay, volumeOf(stayOut)).value()
}

func TestAutoEffortCeiling(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ceiling string
		want    contract.Effort
	}{
		{"unset", "", contract.EffortXHigh},
		{"high", "high", contract.EffortHigh},
		{"xhigh", "xhigh", contract.EffortXHigh},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(doc map[string]any) {
				if tc.ceiling != "" {
					doc["policy"] = map[string]any{"effortCeiling": tc.ceiling}
				}
			})
			in.AllowedModels = []string{"a"}
			in.Scope.Pin.E = "low"
			in.Scope.Auto.Demand = new(uint8(3))
			in.Scope.Auto.RoutedDemand = new(3.0)
			in.Scope.Auto.FB.Value = new(uint64(10))
			in.Advice = definite(contract.TierHigh)
			got := chooseTest(t, in)
			if got.Selected == nil || got.Selected.Effort != tc.want {
				t.Fatalf("selection = %+v, want %s", got.Selected, tc.want)
			}
		})
	}
}

func TestHeldStrongestIncumbentReportsHoldOnEscalation(t *testing.T) {
	in := autoInput(t)
	in.AllowedModels = []string{"b"}
	in.Scope.Pin.M, in.Scope.Pin.E = "b", "high"
	in.Scope.Auto.Demand, in.Scope.Auto.RoutedDemand = new(uint8(3)), new(3.0)
	in.Failure = &turn.Failure{Signature: "ab", Index: 2}
	control := chooseTest(t, in)
	if control.Selected == nil || control.Selected.Model != "b" || control.Outcome != "escalation-exhausted" {
		t.Fatalf("unheld control = %+v", control)
	}
	in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Minute)}
	got := chooseTest(t, in)
	if got.Selected != nil || got.Reason != contract.ReasonHold {
		t.Fatalf("held escalation = %+v", got)
	}
}

func TestHoldReasonRequiresCausalCandidate(t *testing.T) {
	for _, tc := range []struct {
		name             string
		hold, affordable bool
		want             contract.Reason
	}{
		{"cash capped", false, false, contract.ReasonGateRejected},
		{"cash capped and held", true, false, contract.ReasonGateRejected},
		{"affordable but held", true, true, contract.ReasonHold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(doc map[string]any) { doc["policy"] = map[string]any{"effortCeiling": "high"} })
			in.Scope.Pin = nil
			in.AllowedModels = []string{"a"}
			if tc.hold {
				in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Minute)}
			}
			in.Cost = func(CostInput) CostEstimate {
				cold := 3.0
				if tc.affordable {
					cold = 1
				}
				return CostEstimate{Move: Arm{Known: true, ColdWriteKnown: true, ColdWriteUSD: cold}}
			}
			got := chooseTest(t, in)
			if got.Reason != tc.want {
				t.Fatalf("reason = %s, want %s", got.Reason, tc.want)
			}
		})
	}
}

func TestEffortCeilingFiltersUnpinnedDefault(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) { doc["policy"] = map[string]any{"effortCeiling": "high"} })
	in.AllowedModels = []string{"a"}
	in.Scope.Pin = nil
	in.Auto.DefaultEffort = contract.EffortXHigh
	in.Scope.Auto.Demand = new(uint8(3))
	in.Scope.Auto.RoutedDemand = new(3.0)
	in.Advice = definite(contract.TierHigh)
	got := chooseTest(t, in)
	if got.Selected == nil || got.Selected.Effort != contract.EffortHigh {
		t.Fatalf("unpinned above-ceiling default was nominated: %+v", got.Selected)
	}
}

func TestEffortCeilingHeldAlternativesDoNotNominateIncumbent(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) {
		doc["policy"] = map[string]any{"effortCeiling": "high"}
		models := doc["models"].(map[string]any)
		models["solo"] = map[string]any{"id": "solo", "gateway_model": "solo", "provider": "p", "efforts": map[string]any{"xhigh": map[string]any{}}, "contextWindow": 1000, "capability": map[string]any{"xhigh": 3}}
		doc["candidateOrder"] = []string{"solo", "a", "b", "c", "stand"}
	})
	in.AllowedModels = []string{"solo", "a"}
	in.Scope.Pin.M, in.Scope.Pin.E = "solo", "xhigh"
	in.Scope.Auto.Demand, in.Scope.Auto.RoutedDemand = new(uint8(3)), new(3.0)
	in.Advice = definite(contract.TierHigh)
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Minute)}
	got := chooseTest(t, in)
	if got.Selected != nil || got.Reason != contract.ReasonHold {
		t.Fatalf("held alternatives selected an above-ceiling incumbent: %+v", got)
	}
}

func TestLineageResetHasNoPricedStay(t *testing.T) {
	in := autoInput(t)
	in.Scope.Auto = &contract.AutoState{Act: new("docs")}
	in.Scope.Vote.Route = &contract.VoteRoute{Model: "a", Effort: "medium"}
	in.Scope.Pin = nil
	in.Point = contract.ReasonLineageReset
	calls := 0
	in.Cost = func(cost CostInput) CostEstimate {
		calls++
		if cost.Stay.Alias != "" {
			t.Errorf("lineage reset priced a stay arm: %+v", cost.Stay)
		}
		return CostEstimate{Move: Arm{Known: true}}
	}
	chooseTest(t, in)
	if calls == 0 {
		t.Fatal("no candidates were priced")
	}
}

func TestLineageResetCanChooseCheaperRouteWithoutPin(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) {
		doc["cache"] = map[string]string{"mode": "disabled", "effortScope": "shared"}
		doc["models"].(map[string]any)["b"].(map[string]any)["input"] = 0
	})
	in.Scope.Pin = nil
	in.Scope.Auto = &contract.AutoState{Act: new("code")}
	in.Scope.Vote.Dwell = 0
	in.Scope.Vote.Route = &contract.VoteRoute{Model: "b", Effort: "high"}
	in.Point = contract.ReasonLineageReset
	in.Cost = GatewayCost
	in.InputTokens = new(100)
	in.View.MaxTokens = 100
	model, _ := in.Catalog.Model("b")
	in.Scope.Output = map[string]contract.OutputObservation{OutputIdentity(model, "high"): {At: 1, Out: 400}}
	got := chooseTest(t, in)
	if got.Selected == nil || got.Selected.Model != "a" {
		t.Fatalf("lineage reset did not choose cheaper route: %+v", got)
	}
	in.Scope.Output[OutputIdentity(model, "high")] = contract.OutputObservation{At: 1, Out: 0}
	got = chooseTest(t, in)
	if got.Selected == nil || got.Selected.Model != "b" {
		t.Fatalf("lineage reset ignored cheaper measured output: %+v", got)
	}
}

func TestAutoCeilingAfterAcknowledgedEscalation(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) { doc["policy"] = map[string]any{"effortCeiling": "high"} })
	in.AllowedModels = []string{"a"}
	in.Scope.Pin.E = "xhigh"
	in.Scope.Auto.Demand = new(uint8(3))
	in.Scope.Auto.RoutedDemand = new(3.0)
	in.Scope.Auto.DemandCause = new(contract.DemandEscalation)
	in.Scope.Fail = &contract.Failure{Esc: new("ab"), Hold: 100}
	in.Advice = definite(contract.TierHigh)
	got := chooseTest(t, in)
	if got.Selected == nil || got.Selected.Effort != contract.EffortXHigh || got.Outcome == "same-route" || got.Auto.EscalationSelection != "" {
		t.Fatalf("acknowledged escalation hold = %+v", got)
	}
	in.Scope.Pin.E = "high"
	got = chooseTest(t, in)
	if got.Selected == nil || got.Selected.Effort != contract.EffortHigh || got.Auto.EscalationSelection != "" {
		t.Fatalf("acknowledged hold nominated above ceiling: %+v", got)
	}
}

func TestEffortCeilingExcludesAboveLimitIncumbent(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) { doc["policy"] = map[string]any{"effortCeiling": "high"} })
	in.Scope.Pin.E = "xhigh"
	a := newAuto(in, false)
	a.incumbentRoute()
	for _, c := range a.candidates(false, true) {
		if effortRank(c.route.Effort) > effortRank(contract.EffortHigh) {
			t.Fatalf("above-ceiling candidate was nominated: %+v", c)
		}
	}
}

func TestEffortCeilingSkipsPricingExcludedCandidates(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) { doc["policy"] = map[string]any{"effortCeiling": "low"} })
	calls := 0
	in.Cost = func(cost CostInput) CostEstimate {
		calls++
		if effortRank(cost.Move.Effort) > effortRank(contract.EffortLow) {
			t.Errorf("priced excluded effort %s", cost.Move.Effort)
		}
		return CostEstimate{Move: Arm{Known: true}}
	}
	chooseTest(t, in)
	if calls == 0 {
		t.Fatal("no eligible candidates priced")
	}
}

func TestEffortCeilingAllowsEscalationHeadroom(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) {
		doc["policy"] = map[string]any{"effortCeiling": "high"}
	})
	in.AllowedModels = []string{"a"}
	in.Scope.Pin.E = "medium"
	in.Scope.Auto.Headroom = new(true)
	in.Scope.Auto.Demand = new(uint8(3))
	in.Scope.Auto.RoutedDemand = new(1.0)
	in.Advice = definite(contract.TierHigh)
	got := chooseTest(t, in)
	if got.Selected == nil || got.Selected.Effort != contract.EffortXHigh || got.Auto.EscalationSelection != AutoStronger {
		t.Fatalf("selection = %+v, escalation = %s; want xhigh stronger target", got.Selected, got.Auto.EscalationSelection)
	}
}

func TestEffortCeilingAllowsFreshFailureEscalation(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) { doc["policy"] = map[string]any{"effortCeiling": "high"} })
	in.AllowedModels = []string{"a"}
	in.Scope.Pin.E = "medium"
	in.Failure = &turn.Failure{Signature: "ab", Index: 2}
	in.Advice = definite(contract.TierMedium)
	got := chooseTest(t, in)
	if got.Selected == nil || got.Selected.Effort != contract.EffortXHigh || got.Auto.EscalationSelection != AutoStronger {
		t.Fatalf("fresh escalation did not nominate xhigh: %+v", got)
	}
	in.Failure = nil
	got = chooseTest(t, in)
	if got.Selected != nil && effortRank(got.Selected.Effort) > effortRank(contract.EffortHigh) {
		t.Fatalf("ordinary nomination exceeded ceiling: %+v", got)
	}
}

func TestEffortCeilingAllowsPendingEscalation(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) { doc["policy"] = map[string]any{"effortCeiling": "high"} })
	in.AllowedModels = []string{"a"}
	in.Scope.Pin.E = "medium"
	in.Scope.Auto.Headroom = new(false)
	in.Scope.Auto.EP = contract.Nullable[uint64]{Present: true, Value: new(uint64(9))}
	in.Scope.Auto.Demand = new(uint8(3))
	in.Scope.Auto.RoutedDemand = new(1.0)
	in.Advice = definite(contract.TierHigh)
	got := chooseTest(t, in)
	if got.Selected == nil || got.Selected.Effort != contract.EffortXHigh || got.Auto.EscalationSelection != AutoStronger {
		t.Fatalf("pending escalation did not nominate xhigh: %+v", got)
	}
}

func TestEffortCeilingRejectsInvalidConfiguration(t *testing.T) {
	for _, policy := range []map[string]any{
		{"policy": map[string]any{"effortCeiling": "invalid"}},
		{"modes": map[string]any{"cost": map[string]any{"policy": map[string]any{"effortCeiling": "high"}}}},
	} {
		var doc map[string]any
		if err := json.Unmarshal([]byte(sampleCatalog), &doc); err != nil {
			t.Fatal(err)
		}
		for key, value := range policy {
			doc[key] = value
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.Parse(raw); err == nil {
			t.Fatalf("accepted invalid ceiling config: %s", raw)
		}
	}
}

func TestOutputScaleValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scale map[string]float64
		valid bool
	}{
		{"valid", map[string]float64{"low": .5, "high": 2}, true},
		{"zero", map[string]float64{"low": 0}, false},
		{"negative", map[string]float64{"low": -1}, false},
		{"unknown effort", map[string]float64{"max": 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal([]byte(sampleCatalog), &doc); err != nil {
				t.Fatal(err)
			}
			doc["models"].(map[string]any)["a"].(map[string]any)["outputScale"] = tc.scale
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			_, err = catalog.Parse(raw)
			if (err == nil) != tc.valid {
				t.Fatalf("parse error = %v; valid = %t", err, tc.valid)
			}
		})
	}
}

func TestOutputSamplesPrecedeFallback(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		a := doc["models"].(map[string]any)["a"].(map[string]any)
		a["outputScale"] = map[string]float64{"low": .5, "high": 1}
	})
	m, _ := c.Model("a")
	low, high := Selection{Alias: "a", Effort: "low"}, Selection{Alias: "a", Effort: "high"}
	in := CostInput{Catalog: c, Outputs: map[string]contract.OutputObservation{
		OutputIdentity(m, "low"): {At: 1, Out: 200},
	}}
	if got := outputEstimateForTest(in, high, 1024, Selection{}, 0); got != 400 {
		t.Fatalf("other effort: got %g, want 400", got)
	}
	in.Outputs[OutputIdentity(m, "high")] = contract.OutputObservation{At: 0, Out: 300}
	if got := outputEstimateForTest(in, high, 1024, Selection{}, 0); got != 300 {
		t.Fatalf("exact effort: got %g, want 300", got)
	}
	delete(in.Outputs, OutputIdentity(m, "low"))
	if got := outputEstimateForTest(in, low, 1024, Selection{}, 0); got != 150 {
		t.Fatalf("scaled high sample: got %g, want 150", got)
	}
}

func TestScaleOutputAvoidsIntermediateOverflow(t *testing.T) {
	for _, tc := range []struct{ out, target, source, want float64 }{{650, .875, 1.25, 455}, {45, 7, 5, 63}} {
		if got := scaleOutput(volumeOf(tc.out), tc.target, tc.source).value(); got != tc.want {
			t.Errorf("scale %g * %g / %g = %.17g, want %g", tc.out, tc.target, tc.source, got, tc.want)
		}
	}
	if got := scaleOutput(volumeOf(101), 1.4, .7).value(); got != 202 {
		t.Fatalf("exact scale ratio returned %g", got)
	}
	if got := scaleOutput(volumeOf(15), 1.1, 1.1).value(); got != 15 {
		t.Fatalf("equal decimal scales returned %g", got)
	}
	if got := scaleOutput(volumeOf(1024), 1e307, 1e307).value(); got != 1024 {
		t.Fatalf("equal large scales returned %g", got)
	}
	if got := scaleOutput(volumeOf(1024), 1e307, 5e306).value(); got != 2048 {
		t.Fatalf("unequal large scales returned %g", got)
	}
}

func TestUnequalScalesKeepIncumbentOnCostTie(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		models := doc["models"].(map[string]any)
		a := models["a"].(map[string]any)
		b := models["b"].(map[string]any)
		a["input"], a["output"], a["outputScale"] = 1, 10, map[string]float64{"low": .875}
		b["input"], b["output"], b["outputScale"] = 1, 7, map[string]float64{"high": 1.25}
		doc["cache"] = map[string]string{"mode": "disabled", "effortScope": "shared"}
	})
	m, _ := c.Model("b")
	high := Selection{Alias: "b", Model: "b", Effort: "high"}
	low := Selection{Alias: "a", Model: "a", Effort: "low"}
	in := CostInput{Catalog: c, Stay: high, Move: high, Tokens: 100, Horizon: 5, Outputs: map[string]contract.OutputObservation{OutputIdentity(m, "high"): {Out: 650}}}
	incumbent := autoCandidate{route: high, incumbent: true, capability: new(2.0), cost: GatewayCost(in)}
	in.Move = low
	alternative := autoCandidate{route: low, capability: new(2.0), cost: GatewayCost(in)}
	if alternative.cost.Move.HorizonUSD != incumbent.cost.Move.HorizonUSD || betterTarget(&alternative, &incumbent, 2) {
		t.Fatalf("unequal scales broke incumbent tie: incumbent=%+v alternative=%+v", incumbent.cost, alternative.cost)
	}
}

func TestEqualScalesKeepIncumbentOnCostTie(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		a := doc["models"].(map[string]any)["a"].(map[string]any)
		a["outputScale"] = map[string]float64{"low": 1.1, "high": 1.1}
	})
	m, _ := c.Model("a")
	high := Selection{Alias: "a", Model: "a", Effort: "high"}
	low := Selection{Alias: "a", Model: "a", Effort: "low"}
	in := CostInput{Catalog: c, Stay: high, Move: high, Horizon: 1,
		Outputs: map[string]contract.OutputObservation{OutputIdentity(m, "high"): {Out: 15}}}
	incumbent := autoCandidate{route: high, incumbent: true, capability: new(2.0), cost: GatewayCost(in)}
	in.Move = low
	alternative := autoCandidate{route: low, capability: new(2.0), cost: GatewayCost(in)}
	if alternative.cost.Move.HorizonUSD != incumbent.cost.Move.HorizonUSD || betterTarget(&alternative, &incumbent, 2) {
		t.Fatalf("equal scales broke incumbent tie: incumbent=%+v alternative=%+v", incumbent.cost, alternative.cost)
	}
}

func TestBarPreservesInclusiveBoundaryAndAvoidsOverflow(t *testing.T) {
	if got := bar(.9, .08, .5, 1.5, true); got != .96 {
		t.Fatalf("ordinary threshold = %.17g, want .96", got)
	}
	for _, tc := range []struct{ tax, pivot, want float64 }{
		{1e308, 1e308, .85},
		{1.5e308, 1e308, .86},
		{1e308, 1.5e308, .84},
	} {
		if got := bar(.8, .1, tc.pivot, tc.tax, true); math.Abs(got-tc.want) > 1e-15 {
			t.Errorf("bar(%g, %g) = %g, want %g", tc.tax, tc.pivot, got, tc.want)
		}
	}
}

func TestDowngradeTaxOverflowUsesMaximumBar(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		a := doc["models"].(map[string]any)["a"].(map[string]any)
		a["outputScale"] = map[string]float64{"low": 1e307, "high": 1}
		a["output"] = 10000
	})
	in := CostInput{Catalog: c, Stay: Selection{Alias: "a", Effort: "high"}, Move: Selection{Alias: "a", Effort: "low"}, MaxTokens: 1024, Horizon: 1, DowngradeHorizon: 5}
	got := GatewayCost(in)
	if got.Known || !got.Move.Known || bar(.9, .08, 1e308, got.DowngradeTaxUSD, got.Known) != .98 {
		t.Fatalf("overflowing downgrade tax = %+v, bar = %g", got, bar(.9, .08, 1e308, got.DowngradeTaxUSD, got.Known))
	}
}

func TestOutputPriceWithSubnormalTokenEstimate(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		a := doc["models"].(map[string]any)["a"].(map[string]any)
		a["input"], a["output"] = 0, 1e300
		a["outputScale"] = map[string]float64{"low": 1e-200, "high": 3e123}
		a["longContext"] = map[string]any{"above": 1, "multiplier": 1e30}
	})
	in := CostInput{Catalog: c, Move: Selection{Alias: "a", Effort: "low"}, Tokens: 2, MaxTokens: 1, Horizon: 1}
	got := GatewayCost(in).Move
	if !got.Known || math.Abs(got.FirstUSD/(10.0/3)-1) > 1e-12 {
		t.Fatalf("subnormal token estimate cost = %+v", got)
	}
}

func TestOutputPriceWithSubnormalIntermediate(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		a := doc["models"].(map[string]any)["a"].(map[string]any)
		a["input"], a["output"] = 0, 3e-124
		a["outputScale"] = map[string]float64{"low": 1e-200, "high": 1}
		a["longContext"] = map[string]any{"above": 1, "multiplier": 1e300}
	})
	in := CostInput{Catalog: c, Move: Selection{Alias: "a", Effort: "low"}, Tokens: 2, MaxTokens: 1, Horizon: 1}
	got := GatewayCost(in).Move
	if !got.Known || math.Abs(got.FirstUSD/3e-30-1) > 1e-12 {
		t.Fatalf("subnormal output cost = %+v", got)
	}
}

func TestOutputPriceWithUnderflowingCombinedMultipliers(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		a := doc["models"].(map[string]any)["a"].(map[string]any)
		a["input"], a["output"] = 0, 1e6
		a["outputScale"] = map[string]float64{"low": 1e200, "high": 1e-200}
		a["longContext"] = map[string]any{"above": 1, "multiplier": 1e-200}
		a["offPeak"] = map[string]any{"multiplier": 1e-200, "peakDays": []int{1}, "peakHoursUtc": [][]int{{8, 16}}}
	})
	in := CostInput{Catalog: c, Move: Selection{Alias: "a", Effort: "low"}, Tokens: 2, MaxTokens: 1, Horizon: 1, Now: time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)}
	got := GatewayCost(in).Move
	if !got.Known || math.Abs(got.FirstUSD-1) > 1e-12 {
		t.Fatalf("underflowed multipliers output cost = %+v", got)
	}
}

func TestOutputPriceAvoidsIntermediateUnderflow(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		a := doc["models"].(map[string]any)["a"].(map[string]any)
		a["input"], a["output"] = 0, 1e-130
		a["outputScale"] = map[string]float64{"low": 1e-200, "high": 1}
		a["longContext"] = map[string]any{"above": 1, "multiplier": 1e300}
	})
	in := CostInput{Catalog: c, Move: Selection{Alias: "a", Effort: "low"}, Tokens: 2, MaxTokens: 1, Horizon: 1}
	got := GatewayCost(in).Move
	if !got.Known || math.Abs(got.FirstUSD/1e-36-1) > 1e-12 {
		t.Fatalf("underflowed output cost = %+v", got)
	}
}

func TestOutputPriceAvoidsIntermediateOverflow(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		a := doc["models"].(map[string]any)["a"].(map[string]any)
		a["outputScale"] = map[string]float64{"low": 1e306, "high": 1}
	})
	in := CostInput{Catalog: c, Move: Selection{Alias: "a", Effort: "low"}, MaxTokens: 1024, Horizon: 1}
	got := GatewayCost(in).Move
	if !got.Known || math.IsInf(got.FirstUSD, 0) || math.Abs(got.FirstUSD/2.048e303-1) > 1e-12 {
		t.Fatalf("large but representable output cost = %+v", got)
	}
}

func TestRemovedEffortSampleStillPricesCandidate(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		model := doc["models"].(map[string]any)["a"].(map[string]any)
		delete(model["efforts"].(map[string]any), "xhigh")
	})
	m, _ := c.Model("a")
	in := CostInput{Catalog: c, Outputs: map[string]contract.OutputObservation{
		OutputIdentity(m, "low"):   {At: 1, Out: 200},
		OutputIdentity(m, "xhigh"): {At: 2, Out: 4000},
	}}
	if got := outputEstimateForTest(in, Selection{Alias: "a", Effort: "high"}, 1024, Selection{}, 0); got != 4000 {
		t.Fatalf("removed effort sample = %g, want 4000", got)
	}
}

func TestSharedLegacyCacheDoesNotSupplyOutput(t *testing.T) {
	c := testCatalog(t, nil)
	m, _ := c.Model("a")
	s := Selection{Alias: "a", Model: "a", Effort: "high"}
	in := CostInput{Catalog: c, Stay: s, Move: s, Tokens: 10, MaxTokens: 100, Horizon: 1, Now: time.UnixMilli(1),
		Observations: map[string]contract.CacheObservation{CacheIdentity(m, "", "high", c.CacheFor("a")): {Reads: 10, Out: 1}}}
	got := GatewayCost(in).Move
	if !got.Known || math.Abs(got.FirstUSD-(10.0*0.5+100*2)/1e6) > 1e-12 {
		t.Fatalf("legacy shared sample affected output: %+v", got)
	}
	in.Outputs = map[string]contract.OutputObservation{OutputIdentity(m, "high"): {Out: 5}}
	if got = GatewayCost(in).Move; math.Abs(got.FirstUSD-(10.0*0.5+5*2)/1e6) > 1e-12 {
		t.Fatalf("separate output sample ignored: %+v", got)
	}
}

func TestSharedCacheStillPricesEffortSwitch(t *testing.T) {
	c := testCatalog(t, nil)
	m, _ := c.Model("a")
	in := CostInput{Catalog: c, Stay: Selection{Alias: "a", Model: "a", Effort: "low"}, Move: Selection{Alias: "a", Model: "a", Effort: "high"}, Horizon: 1, DowngradeHorizon: 1,
		Outputs: map[string]contract.OutputObservation{OutputIdentity(m, "low"): {Out: 100}, OutputIdentity(m, "high"): {Out: 1100}}}
	got := GatewayCost(in)
	if !got.Known || math.Abs(got.SwitchTaxUSD-.002) > 1e-12 {
		t.Fatalf("switch tax = %+v, want .002", got)
	}
	in.Outputs[OutputIdentity(m, "high")] = contract.OutputObservation{Out: 100}
	if got = GatewayCost(in); got.SwitchTaxUSD != 0 {
		t.Fatalf("equal output has tax %+v", got)
	}
}

func TestOutputEstimateUsesStayScaleAcrossModels(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		models := doc["models"].(map[string]any)
		models["a"].(map[string]any)["outputScale"] = map[string]float64{"low": .5, "high": 1}
		models["b"].(map[string]any)["outputScale"] = map[string]float64{"high": 2}
	})
	stay := Selection{Alias: "b", Effort: "high"}
	move := Selection{Alias: "a", Effort: "low"}
	in := CostInput{Catalog: c}
	if got := outputEstimateForTest(in, move, 1024, stay, 400); got != 100 {
		t.Fatalf("scaled stay output = %g, want 100", got)
	}
	m, _ := c.Model("b")
	priced := GatewayCost(CostInput{Catalog: c, Stay: stay, Move: move, Horizon: 1, Outputs: map[string]contract.OutputObservation{OutputIdentity(m, "high"): {Out: 400}}})
	if !priced.Move.Known || math.Abs(priced.Move.FirstUSD-.0002) > 1e-12 {
		t.Fatalf("measured cross-model output cost = %+v", priced.Move)
	}
	stay.Effort = "low" // no source scale
	if got := outputEstimateForTest(in, move, 1024, stay, 400); got != 400 {
		t.Fatalf("missing source scale = %g, want unscaled 400", got)
	}
}

func TestOutputScaleFallback(t *testing.T) {
	c := testCatalog(t, func(doc map[string]any) {
		a := doc["models"].(map[string]any)["a"].(map[string]any)
		a["outputScale"] = map[string]float64{"low": .5, "high": 1}
		a["cache"] = map[string]string{"mode": "disabled"}
	})
	in := CostInput{Catalog: c, Move: Selection{Alias: "a", Effort: "low"}, Tokens: 0, MaxTokens: 1024, Horizon: 1}
	got := GatewayCost(in).Move
	if !got.Known || math.Abs(got.HorizonUSD-1024.0/1e6) > 1e-12 {
		t.Fatalf("low effort cost = %+v, want 512 output tokens at 2 USD per million", got)
	}
}
