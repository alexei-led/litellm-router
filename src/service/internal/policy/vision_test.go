package policy

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestVisionCostModeCrossProvider(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		for _, tc := range []struct {
			name, cacheMode string
			unknownStay     bool
			want            contract.CatalogName
			outcome         string
		}{
			{"no cacheRead", "disabled", false, "a", "downgrade"},
			{"unset move cache", "", false, "a", "downgrade"},
			{"cold write over cap", "explicit", false, "b", "cash-gate"},
			{"unknown stay price", "disabled", true, "b", "margin-gate"},
		} {
			t.Run(string(engine)+"/"+tc.name, func(t *testing.T) {
				in := baseInput(t)
				in.Catalog = testCatalog(t, func(c map[string]any) {
					c["rollout"] = map[string]string{"state": "live", "engine": string(engine)}
					c["mode"], c["baselineTier"] = "cost", "high"
					c["policy"] = map[string]any{"cashCapUsd": .00005}
					c["routes"].(map[string]any)["high"] = map[string]string{"model": "b", "effort": "low"}
					delete(c, "fallbacks")
					a := c["models"].(map[string]any)["a"].(map[string]any)
					b := c["models"].(map[string]any)["b"].(map[string]any)
					a["id"], a["provider"] = "deepseek-flash", "deepseek"
					a["cache"] = map[string]string{}
					if tc.cacheMode != "" {
						a["cache"].(map[string]string)["mode"] = tc.cacheMode
					}
					delete(a, "cacheRead")
					a["capability"] = map[string]int{"low": 1}
					b["id"], b["input"], b["output"], b["cacheRead"] = "claude-sonnet-5-5", 100, 100, 10
					if tc.unknownStay {
						delete(b, "output")
					}
					b["capability"] = map[string]int{"low": 3, "high": 3}
				})
				in.AllowedModels = []string{"a", "b"}
				in.InputTokens, in.View.MaxTokens, in.Cost = new(512), 32, nil
				in.Scope.Pin = &contract.Pin{M: "b", E: "low", D: "p", Tier: new(contract.TierHigh)}
				in.Scope.Vote = &contract.Vote{T: 2, M: 1, Dwell: 8, L: []contract.VoteEntry{{Tier: "low", N: 2, K: 2}}}
				in.Scope.Auto = &contract.AutoState{Demand: new(uint8(3)), RoutedDemand: new(3.0)}
				in.Advice = definite(contract.TierLow)
				in.CompletedSince = true
				b, _ := in.Catalog.Model("b")
				in.Scope.Cache = map[string]contract.CacheObservation{CacheIdentity(b, "", "low", in.Catalog.CacheFor("b")): {At: 1000000, Reads: 512, Out: 32}}
				d := chooseTest(t, in)
				if value(d.Selected).Model != tc.want || d.Outcome != tc.outcome || !d.Estimated || (d.Reason == contract.ReasonCostUnknown) != tc.unknownStay {
					t.Fatalf("route=%+v, outcome=%s, reason=%s, estimated=%t", d.Selected, d.Outcome, d.Reason, d.Estimated)
				}
			})
		}
	}
}

func TestVisionRemappedPinPaysColdCap(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		for _, tc := range []struct {
			provider string
			inputUSD float64
			want     contract.CatalogName
		}{
			{"p", 1000000, "a"}, // The same provider can keep the pin.
			{"q", 1000000, "b"}, // The catalog now points the pin's group at p.
			{"q", 1, "a"},       // A remapped group is still eligible at an affordable price.
		} {
			in := baseInput(t)
			in.Catalog = testCatalog(t, func(c map[string]any) {
				c["rollout"] = map[string]string{"state": "live", "engine": string(engine)}
				c["routes"].(map[string]any)["high"] = map[string]string{"model": "a", "effort": "medium"}
				models := c["models"].(map[string]any)
				a, b := models["a"].(map[string]any), models["b"].(map[string]any)
				a["input"], a["capability"] = tc.inputUSD, map[string]int{"medium": 3}
				b["capability"] = map[string]int{"low": 2, "high": 1}
			})
			in.Scope.Pin.P = tc.provider
			in.RequestedModel, in.Cost = "router/pin-high", nil
			in.AllowedModels, in.InputTokens, in.View.MaxTokens = []string{"a", "b"}, new(512), 32
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.want {
				t.Errorf("%s saved provider %s input %g: got %v, want %s", engine, tc.provider, tc.inputUSD, d.Selected, tc.want)
			}
			if tc.provider == "q" && (d.Estimate == nil || d.Estimate.Cost.Stay.Known || !d.Estimate.Cost.Move.Estimated) {
				t.Errorf("%s remap must price a cold move with no stay arm: %+v", engine, d.Estimate)
			}
			if engine == contract.RolloutAuto {
				in.Point = contract.ReasonPinned
				in.Auto.Reused = &contract.Pending{M: "a", E: "medium", D: "p", P: tc.provider}
				retry, err := ContinueRoute(in)
				if err != nil || value(retry.Selected).Model != tc.want {
					t.Errorf("Auto retry with saved %s input %g: got %v, %v; want %s", tc.provider, tc.inputUSD, retry.Selected, err, tc.want)
				}
			}
		}
	}
}

func TestVisionUnpinnedColdMoveWinsAcrossProviders(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		for _, mode := range []string{"explicit", ""} {
			t.Run(string(engine)+"/cache="+mode, func(t *testing.T) {
				in := baseInput(t)
				in.Catalog = testCatalog(t, func(c map[string]any) {
					c["rollout"] = map[string]string{"state": "live", "engine": string(engine)}
					c["mode"] = "cost"
					c["aliasDefaults"] = map[string]string{"router/auto": "b"}
					models := c["models"].(map[string]any)
					cheap, expensive := models["a"].(map[string]any), models["b"].(map[string]any)
					cheap["id"], cheap["provider"], expensive["id"] = "deepseek-flash", "deepseek", "claude-sonnet-5-5"
					cache := map[string]string{}
					if mode != "" {
						cache["mode"] = mode
					}
					cheap["cache"] = cache
					cheap["capability"] = map[string]int{"low": 1, "medium": 1, "high": 1, "xhigh": 1}
					delete(cheap, "cacheRead")
					delete(c, "fallbacks")
				})
				in.Scope, in.Cost, in.Advice = contract.ScopeSnapshot{N: new(uint64(1))}, nil, definite(contract.TierLow)
				in.AllowedModels, in.InputTokens, in.View.MaxTokens = []string{"a", "b"}, new(400), 32
				d := chooseTest(t, in)
				if value(d.Selected).Model != "a" || d.Estimate == nil || !d.Estimate.Cost.Known || !d.Estimated || d.Estimate.Cost.Move.HorizonUSD <= 0 {
					t.Fatalf("cold estimate did not select the cheaper provider over the alias default: %+v", d)
				}
			})
		}
	}
}

func TestVisionOutputEstimate(t *testing.T) {
	c := testCatalog(t, func(c map[string]any) {
		c["policy"] = map[string]int{"outputEstimateTokens": 35}
		a := c["models"].(map[string]any)["a"].(map[string]any)
		a["cache"] = map[string]string{"mode": "automatic", "effortScope": "separate"}
		delete(a, "cacheRead")
	})
	m, _ := c.Model("b")
	a, _ := c.Model("a")
	stay := Selection{Alias: "b", Effort: "high"}
	move := Selection{Alias: "a", Effort: "low"}
	observations := map[string]contract.CacheObservation{CacheIdentity(m, "", "high", c.CacheFor("b")): {At: 1000, Reads: 1, Out: 77}}
	in := CostInput{Catalog: c, Stay: stay, Move: move, Tokens: 1, MaxTokens: 12, Horizon: 2, Now: time.UnixMilli(1000), Observations: observations, Outputs: map[string]contract.OutputObservation{OutputIdentity(m, "high"): {At: 1000, Out: 77}}}
	check := func(wantOut float64, estimated bool) {
		t.Helper()
		got := GatewayCost(in).Move
		// No cacheRead: use input pricing for both first and steady requests.
		if !got.Known || got.Estimated != estimated || got.Warm || math.Abs(got.HorizonUSD-2*(1+2*wantOut)/1e6) > 1e-12 {
			t.Fatalf("move=%+v, want %g output tokens, estimated=%t", got, wantOut, estimated)
		}
	}
	check(77, true)
	in.Stay = Selection{}
	check(12, true)
	in.MaxTokens = 0
	check(0, true)
	in.MaxTokens = 100
	check(35, true)
	in.Stay = stay
	observations[CacheIdentity(a, "", "low", c.CacheFor("a"))] = contract.CacheObservation{At: 1000, Reads: 1, Out: 0}
	in.Outputs[OutputIdentity(a, "low")] = contract.OutputObservation{At: 1000, Out: 0}
	check(0, false)
}

func TestVisionAcceptedPhase(t *testing.T) {
	for _, tc := range []struct {
		activity, want contract.Activity
		phase          contract.PhaseChoice
		mass           contract.Probability
	}{
		{contract.ActivityCode, contract.ActivityOps, contract.PhaseVerify, .6},
		{contract.ActivityDocs, contract.ActivityOps, contract.PhaseExecute, 1},
		{contract.ActivityOps, contract.ActivityDebug, contract.PhaseReason, .6},
		{contract.ActivityOps, contract.ActivityCode, contract.PhaseProduce, .6},
		{contract.ActivityCode, contract.ActivityCode, contract.PhaseVerify, .59},
	} {
		for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
			in := baseInput(t)
			in.Catalog = testCatalog(t, func(c map[string]any) {
				c["rollout"] = map[string]string{"state": "live", "engine": string(engine)}
			})
			in.Advice = answer(contract.TierLow, tc.activity, 1, contract.TierProbabilities{Low: 1})
			in.Advice.Phase = contract.Nullable[contract.Phase]{Present: true, Value: &contract.Phase{Choice: tc.phase, P: tc.mass}}
			if d := chooseTest(t, in); d.Activity != tc.want {
				t.Errorf("%s: %s/%s (%.2f) got %q want %q", engine, tc.activity, tc.phase, tc.mass, d.Activity, tc.want)
			}
		}
	}
}

func TestVisionTableHeldRouteFiltersColdFallback(t *testing.T) {
	for _, tc := range []struct {
		name       string
		inputPrice float64
		heldPin    bool
		want       contract.CatalogName
	}{
		{"under cap", 1, false, "stand"},
		{"over cap", 1000000, false, ""},
		{"over-cap held pin, classifier unavailable", 1, true, "stand"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput(t)
			in.Catalog = testCatalog(t, func(c map[string]any) {
				m := c["models"].(map[string]any)["stand"].(map[string]any)
				m["input"], m["output"] = tc.inputPrice, 1
				if tc.heldPin {
					c["models"].(map[string]any)["a"].(map[string]any)["input"] = 1000000
				}
			})
			in.InputTokens, in.View.MaxTokens, in.Cost = new(400), 32, nil
			in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Minute)}
			in.AllowedModels = []string{"a", "stand"}
			if !tc.heldPin {
				in.Scope.Pin = nil
				in.Advice = definite(contract.TierLow)
			}
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.want || d.Reason != contract.ReasonHold {
				t.Fatalf("route=%+v reason=%s; want %q/hold", d.Selected, d.Reason, tc.want)
			}
			if tc.want == "" && (!d.Estimated || d.Estimate == nil || !d.Estimate.Cost.Move.overCap(in.Catalog.Policy().CashCapUSD)) {
				t.Fatalf("exhausted hold search lost the rejected stand-in price: %+v", d)
			}
		})
	}
}

func TestVisionTableContinuationRetainsPhaseAdjustedTier(t *testing.T) {
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(c map[string]any) {
		c["activities"].(map[string]any)["ops"] = map[string]any{"low": map[string]string{"effort": "high"}}
	})
	in.Advice = answer(contract.TierLow, contract.ActivityCode, 1, contract.TierProbabilities{Low: 1})
	phase := &contract.Phase{Choice: contract.PhaseVerify, P: 1}
	in.Advice.Phase = contract.Nullable[contract.Phase]{Present: true, Value: phase}
	ask := chooseTest(t, in)
	if ask.Selected == nil || ask.Selected.Effort != contract.EffortHigh || ask.Selected.Tier != contract.TierLow {
		t.Fatalf("ask did not use ops column: %+v", ask.Selected)
	}
	in.Turn, in.Advice = turn.Continuation, nil
	in.Scope.Pin.E = contract.StateEffort(ask.Selected.Effort)
	in.Scope.Rate = &contract.Rate{Act: contract.ActivityCode, Conf: 1, Phase: phase}
	for _, tc := range []struct {
		name     string
		obs      *uint64
		activity contract.Activity
	}{
		{"normal rating", nil, contract.ActivityOps},
		{"same snapshot", new(uint64(len(in.View.Messages))), contract.ActivityOps},
		{"stale review", new(uint64(len(in.View.Messages) + 1)), contract.ActivityCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in.Scope.Rate.Obs = tc.obs
			got, err := ContinueRoute(in)
			if err != nil || got.Activity != tc.activity || value(got.Selected).Effort != contract.EffortHigh {
				t.Fatalf("continuation activity/route = %q/%+v, %v; want %q/high", got.Activity, got.Selected, err, tc.activity)
			}
			if tc.activity == contract.ActivityOps && value(got.Selected).Tier != contract.TierLow {
				t.Fatalf("continuation lost settled tier: %+v", got.Selected)
			}
		})
	}
}

func TestVisionTableModeOutputEstimate(t *testing.T) {
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(c map[string]any) {
		c["mode"] = "cost"
		c["modes"] = map[string]any{"cost": map[string]any{"policy": map[string]int{"outputEstimateTokens": 17}}}
	})
	in.Cost, in.InputTokens, in.View.MaxTokens = nil, new(0), 500
	in.Scope.Pin, in.Advice = nil, definite(contract.TierLow)
	d := chooseTest(t, in)
	want := 2.0 * 17 / 1e6
	if d.Estimate == nil || math.Abs(d.Estimate.Cost.Move.FirstUSD-want) > 1e-12 || !d.Estimated {
		t.Fatalf("expected cost-mode output prior and stored estimate: %+v", d.Estimate)
	}
}

func TestVisionObservedUnknownCacheScope(t *testing.T) {
	c := testCatalog(t, func(c map[string]any) {
		c["cache"] = map[string]string{"mode": "automatic", "effortScope": "unknown"}
	})
	m, _ := c.Model("a")
	in := CostInput{Catalog: c, Move: Selection{Alias: "a", Effort: "low"}, Tokens: 100, MaxTokens: 20, Now: time.UnixMilli(1000)}
	if move := GatewayCost(in).Move; !move.Known || !move.Estimated || move.Warm {
		t.Fatalf("unobserved move must use a cold estimate: %+v", move)
	}
	in.Observations = map[string]contract.CacheObservation{CacheIdentity(m, "", "low", c.CacheFor("a")): {At: 1000, Reads: 100, Out: 10}}
	if move := GatewayCost(in).Move; move.Known || move.Estimated || move.Warm {
		t.Fatalf("unknown effort scope must not prove a warm observed move: %+v", move)
	}
	route := baseInput(t)
	route.Catalog, route.Scope.Pin, route.Cost, route.Now = c, nil, nil, in.Now
	route.RequestedModel = "router/pin-micro"
	route.Scope.Cache = in.Observations
	d := chooseTest(t, route)
	assertRoute(t, d, "a", "low", "pinned")
	if d.Reason != contract.ReasonPinModel || !slices.Contains(d.Secondary, contract.ReasonCostUnknown) {
		t.Fatalf("unknown cache pricing lost its secondary cause: %+v", d)
	}
}

func TestVisionAutoHoldChangesCashGateResult(t *testing.T) {
	in := autoInput(t)
	in.RequestedModel = "router/pin-high"
	in.AllowedModels = []string{"a", "b", "c"}
	in.Cost = func(i CostInput) CostEstimate {
		cost := Arm{Known: true, HorizonUSD: 2}
		if i.Move.Alias == "b" {
			cost.ColdWriteKnown, cost.ColdWriteUSD, cost.HorizonUSD = true, 3, 1
		}
		return CostEstimate{Move: cost, Known: true}
	}
	assertRoute(t, chooseTest(t, in), "a", "medium", "cash-gate")
	in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Minute)}
	d := chooseTest(t, in)
	assertRoute(t, d, "c", "high", "pinned")
	if d.Reason != contract.ReasonHold {
		t.Fatalf("hold changed the selected route: %+v", d)
	}
	in.Cost = func(i CostInput) CostEstimate {
		price := 3.0
		if i.Move.Alias == "c" {
			price++
		}
		return CostEstimate{Known: true, Move: Arm{Known: true, HorizonUSD: price, ColdWriteKnown: true, ColdWriteUSD: price}}
	}
	for _, holds := range []map[string]time.Time{nil, in.HeldModels} {
		in.HeldModels = holds
		d := chooseTest(t, in)
		assertRoute(t, d, "a", "medium", "cash-gate")
		if d.Reason != contract.ReasonPinModel {
			t.Fatalf("a hold that does not change the served pair changed the reason: %+v", d)
		}
	}
}

func TestVisionAutoHeldIncumbentDoesNotLoseStayInProbe(t *testing.T) {
	in := autoInput(t)
	in.RequestedModel = "router/pin-high"
	in.AllowedModels = []string{"a"}
	in.Cost = func(CostInput) CostEstimate {
		return CostEstimate{Known: true, Move: Arm{Known: true, HorizonUSD: 3, ColdWriteKnown: true, ColdWriteUSD: 3}}
	}
	assertRoute(t, chooseTest(t, in), "a", "medium", "cash-gate")
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Minute)}
	d := chooseTest(t, in)
	if d.Selected != nil || d.Reason != contract.ReasonHold {
		t.Fatalf("the held incumbent would serve if holds were ignored: %+v", d)
	}
	in.AllowedModels = []string{"a", "b", "c"}
	in.Cost = func(i CostInput) CostEstimate {
		arm := Arm{Known: true, HorizonUSD: 3}
		if i.Move.Alias == "b" {
			arm.HorizonUSD, arm.ColdWriteUSD, arm.ColdWriteKnown = 1, 3, true
		}
		return CostEstimate{Known: true, Move: arm}
	}
	d = chooseTest(t, in)
	assertRoute(t, d, "c", "high", "pinned")
	if d.Reason != contract.ReasonHold {
		t.Fatalf("without the hold the preferred over-cap move would keep the incumbent: %+v", d)
	}
}

func TestVisionTableCashRejectionPreservesHoldOnReplacement(t *testing.T) {
	in := baseInput(t)
	in.RequestedModel, in.Scope.Pin = "router/pin-high", nil
	in.AllowedModels = []string{"a", "b", "stand"}
	for _, cheaperTier := range []bool{false, true} {
		in.Cost = func(i CostInput) CostEstimate {
			price := 1.0
			if i.Move.Alias == "b" && (!cheaperTier || i.Move.Effort == "high") {
				price = 3
			}
			return CostEstimate{Known: true, Move: Arm{Known: true, HorizonUSD: price, ColdWriteKnown: true, ColdWriteUSD: price}}
		}
		in.HeldModels = nil
		assertRoute(t, chooseTest(t, in), "a", "low", "pinned")
		in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Minute)}
		d := chooseTest(t, in)
		assertRoute(t, d, "stand", "low", "model-held")
		if d.Reason != contract.ReasonHold || !d.SuppressPolicy || d.CanVote || d.Vote != nil {
			t.Fatalf("held replacement must use the stand-in without staging a vote: %+v", d)
		}
	}
}

func TestVisionTableHoldDoesNotRescueOverCapTarget(t *testing.T) {
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(c map[string]any) {
		routes := c["routes"].(map[string]any)
		routes["low"] = map[string]string{"model": "b", "effort": "high"}
		routes["medium"] = map[string]string{"model": "a", "effort": "medium"}
	})
	in.RequestedModel, in.Scope.Pin = "router/pin-low", nil
	in.AllowedModels = []string{"a", "b"}
	in.Cost = func(i CostInput) CostEstimate {
		price := 1.0
		if i.Move.Alias == "b" && i.Move.Effort == "high" {
			price = 3
		}
		return CostEstimate{Known: true, Move: Arm{Known: true, HorizonUSD: price, ColdWriteKnown: true, ColdWriteUSD: price}}
	}
	for _, holds := range []map[string]time.Time{nil, {"b": in.Now.Add(time.Minute)}} {
		in.HeldModels = holds
		d := chooseTest(t, in)
		assertRoute(t, d, "a", "low", "pinned")
		if d.Reason != contract.ReasonPinModel || slices.Contains(d.Secondary, contract.ReasonHold) {
			t.Fatalf("an independently over-cap route must not report its hold: %+v", d)
		}
	}
}

func TestVisionTablePricesIncompatiblePinReplacement(t *testing.T) {
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(c map[string]any) {
		a := c["models"].(map[string]any)["a"].(map[string]any)
		a["input"] = 1000000
	})
	in.Scope.Pin, in.Cost = nil, nil
	in.Advice = definite(contract.TierHigh)
	in.AllowedModels, in.InputTokens, in.View.MaxTokens = []string{"a"}, new(512), 32
	for _, requested := range []string{"router/pin-high", "router/auto"} {
		in.RequestedModel = requested
		d := chooseTest(t, in)
		if d.Selected != nil || d.Reason != contract.ReasonGateRejected || !d.Estimated || d.Estimate == nil || !d.Estimate.Cost.Move.overCap(in.Catalog.Policy().CashCapUSD) {
			t.Errorf("%s exhausted replacements lost their estimated cold-write price: %+v", requested, d)
		}
	}
}

func TestVisionTableRecordsColdBaselineInsteadOfRejectedMoveCost(t *testing.T) {
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(c map[string]any) {
		delete(c["models"].(map[string]any)["b"].(map[string]any), "output")
	})
	in.Scope.Pin, in.Cost = nil, nil
	in.Advice = answer(contract.TierMedium, contract.ActivityUncertain, .7, contract.TierProbabilities{Medium: .7, Low: .3})
	in.InputTokens, in.View.MaxTokens = new(512), 32
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "upgrade-pending")
	if d.Estimate == nil || !d.Estimate.Cost.Move.Estimated || !d.Estimate.Cost.Known || !slices.Contains(d.Secondary, contract.ReasonCostUnknown) {
		t.Fatalf("baseline price and rejected move cause must stay distinct: %+v", d)
	}
}

func TestVisionPinReportsUnknownStayPricing(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		t.Run(string(engine), func(t *testing.T) {
			in := baseInput(t)
			in.Catalog = testCatalog(t, func(c map[string]any) {
				c["rollout"] = map[string]string{"state": "live", "engine": string(engine)}
				models := c["models"].(map[string]any)
				models["a"].(map[string]any)["cache"] = map[string]string{}
				b := models["b"].(map[string]any)
				b["cache"] = map[string]string{"mode": "disabled"}
				b["capability"] = map[string]int{"low": 2, "high": 3}
			})
			in.RequestedModel, in.Cost = "router/pin-high", nil
			in.AllowedModels, in.InputTokens, in.View.MaxTokens = []string{"a", "b"}, new(512), 32
			d := chooseTest(t, in)
			assertRoute(t, d, "b", "high", "pinned")
			if d.Reason != contract.ReasonPinModel || !slices.Contains(d.Secondary, contract.ReasonCostUnknown) || d.Estimate == nil || d.Estimate.Cost.Stay.Known || !d.Estimate.Cost.Move.Known {
				t.Fatalf("unknown stay price must remain a secondary cause: %+v", d)
			}
		})
	}
}

func TestVisionAutoRetryReselectionReportsEstimate(t *testing.T) {
	in := autoInput(t)
	in.Point = contract.ReasonPinned
	in.Auto.Reused = &contract.Pending{M: "b", E: "high", D: "p"}
	in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Minute)}
	in.Cost, in.InputTokens, in.View.MaxTokens = nil, new(100), 32
	d, err := ContinueRoute(in)
	if err != nil || value(d.Selected).Model != "a" || d.Reason != contract.ReasonHold || !d.Estimated || d.Estimate == nil || d.Estimate.Cost.Move.HorizonUSD <= 0 {
		t.Fatalf("retry must report the repriced alternative: %+v, %v", d, err)
	}
}

func TestAutoRetryReselectionHonorsEffortCeiling(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) { doc["policy"] = map[string]any{"effortCeiling": "high"} })
	in.Point = contract.ReasonPinned
	in.Auto.Reused = &contract.Pending{M: "b", E: "high", D: "p"}
	in.Scope.Auto.Demand = new(uint8(3))
	in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Minute)}
	d, err := ContinueRoute(in)
	if err != nil || d.Selected == nil || d.Selected.Effort != contract.EffortHigh {
		t.Fatalf("retry replacement = %+v, %v; want high", d.Selected, err)
	}
}

func TestVisionTableDirectSelectionReportsMissingPrice(t *testing.T) {
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(c map[string]any) {
		delete(c["models"].(map[string]any)["a"].(map[string]any), "output")
	})
	in.Scope.Pin, in.Cost, in.Advice = nil, nil, definite(contract.TierLow)
	d := chooseTest(t, in)
	if value(d.Selected).Model != "a" || d.Estimated || d.Estimate == nil || !d.Estimate.Cost.Move.PriceMissing ||
		!slices.Contains(d.Secondary, contract.ReasonCostUnknown) {
		t.Fatalf("direct selection lost its unknown-price diagnostic: %+v", d)
	}
}
