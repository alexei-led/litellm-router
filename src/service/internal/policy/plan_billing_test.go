package policy

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestAutoPlanSelection(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode         contract.Mode
		demand       uint8
		credit, plan float64
		hold         string
		alsoPlan     bool
		want         contract.CatalogName
		reason       contract.Reason
	}{
		{"cost prefers adequate plan", "cost", 2, 3, 1.5, "", false, "b", "new_ask"},
		{"balanced wants plan below the gap", "balanced", 2, 2.5, 2, "", false, "b", "new_ask"},
		{"balanced takes full credit gap", "balanced", 2, 3, 2, "", false, "a", "new_ask"},
		{"balanced ignores gap below demand two", "balanced", 1, 3, 2, "", false, "b", "new_ask"},
		{"quality seeks headroom first", "quality", 2, 3, 2.5, "", false, "a", "new_ask"},
		{"quality prefers plan with comparable headroom", "quality", 2, 3, 3, "", false, "b", "new_ask"},
		{"unqualified plan cannot win", "cost", 2, 3, 1, "", false, "a", "new_ask"},
		{"below requirement still ranks capability first", "quality", 3, 2.5, 2, "", false, "a", "new_ask"},
		{"held plan account excludes all its efforts", "balanced", 1, 2, 2, "account", false, "a", "hold"},
		{"expiry is exclusive", "balanced", 1, 2, 2, "expired", false, "b", "new_ask"},
		{"balanced takes credits even with an unheld plan", "balanced", 1, 2, 2, "account", true, "a", "hold"},
		{"cost can use an unheld plan", "cost", 2, 2, 2, "account", true, "c", "hold"},
		{"a model hold is not plan account pressure", "balanced", 1, 2, 2, "model", true, "c", "hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(m map[string]any) {
				models := m["models"].(map[string]any)
				for _, v := range []struct {
					alias, account string
					capability     float64
				}{
					{"a", "", tc.credit}, {"b", "plan-b", tc.plan}, {"c", "plan-c", tc.plan},
				} {
					model := models[v.alias].(map[string]any)
					caps := make(map[string]float64)
					for effort := range model["efforts"].(map[string]any) {
						caps[effort] = v.capability
					}
					model["capability"] = caps
					if v.account != "" {
						model["billing"], model["account"] = "plan", v.account
					}
				}
			})
			in.Scope.Pin = nil
			in.Scope.Auto.Demand = &tc.demand
			in.Scope.Auto.RoutedDemand = new(float64(tc.demand))
			in.Advice = definite(tiers()[tc.demand])
			in.Mode, in.Cost, in.InputTokens = tc.mode, nil, new(10)
			if tc.alsoPlan {
				in.AllowedModels = append(in.AllowedModels, "c")
			}
			switch tc.hold {
			case "account":
				in.HeldAccounts = map[string]time.Time{"plan-b": in.Now.Add(time.Second)}
			case "expired":
				in.HeldAccounts = map[string]time.Time{"plan-b": in.Now}
			case "model":
				in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Second)}
			}
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.want || d.Reason != tc.reason {
				t.Fatalf("got %v / %s (%s), want %s / %s", d.Selected, d.Reason, d.Outcome, tc.want, tc.reason)
			}
			move := d.Estimate.Cost.Move
			if tc.want != "a" && (!move.Known || !move.ColdWriteKnown || move.HorizonUSD != 0 || move.ColdWriteUSD != 0 || move.Estimated) {
				t.Fatalf("plan cost is not known zero: %+v", move)
			}
		})
	}
}

func TestAutoMovesToPlanAtUnchangedDemand(t *testing.T) {
	for _, tc := range []struct {
		name     string
		billing  string
		dwell    uint64
		progress bool
		startup  bool
		want     contract.CatalogName
		outcome  string
	}{
		{"credits control", "credits", 8, false, false, "a", "same-route"},
		{"preference after dwell", "plan", 8, false, false, "b", "prefer-plan"},
		{"dwell blocks move", "plan", 0, false, false, "a", "dwell-held"},
		{"in-progress task blocks move", "plan", 8, true, false, "a", "downgrade-held"},
		{"retained pin during engine switch still needs dwell", "plan", 0, false, true, "a", "dwell-held"},
		{"retained pin during engine switch may move after dwell", "plan", 8, false, true, "b", "prefer-plan"},
		{"retained pin during engine switch still needs checkpoint", "plan", 8, true, true, "a", "downgrade-held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(m map[string]any) {
				b := m["models"].(map[string]any)["b"].(map[string]any)
				b["billing"], b["account"] = tc.billing, "plan-b"
				b["capability"] = map[string]float64{"low": 1, "high": 1}
			})
			in.Cost, in.InputTokens, in.Progress = nil, new(10), tc.progress
			in.Scope.Vote.Dwell = tc.dwell
			if tc.startup {
				in.Scope.Auto = nil
				in.Scope.Vote.T = 0
			}
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.want || d.Outcome != tc.outcome {
				t.Fatalf("got %v / %s, want %s / %s", d.Selected, d.Outcome, tc.want, tc.outcome)
			}
		})
	}
}

func TestAutoPlanToCreditsAtUnchangedDemand(t *testing.T) {
	for _, tc := range []struct {
		pressure bool
		advice   contract.Tier
		want     contract.CatalogName
		effort   contract.Effort
		outcome  string
	}{
		{false, contract.TierMedium, "a", "medium", "upgrade-pending"},
		{false, contract.TierHigh, "b", "high", "credit-gap"},
		{true, contract.TierMedium, "b", "low", "plan-pressure"},
	} {
		in := autoInput(t, func(m map[string]any) {
			models := m["models"].(map[string]any)
			a := models["a"].(map[string]any)
			a["billing"], a["account"] = "plan", "plan-a"
			a["capability"] = map[string]float64{"medium": 2}
			c := models["c"].(map[string]any)
			c["billing"], c["account"] = "plan", "plan-c"
		})
		in.Scope.Auto.Demand, in.Scope.Auto.RoutedDemand = new(uint8(2)), new(2.0)
		in.Advice, in.Cost, in.InputTokens = definite(tc.advice), nil, new(10)
		if tc.pressure {
			in.AllowedModels = append(in.AllowedModels, "c")
			in.HeldAccounts = map[string]time.Time{"plan-c": in.Now.Add(time.Second)}
		}
		d := chooseTest(t, in)
		assertRoute(t, d, tc.want, tc.effort, tc.outcome)
	}
}

// Table retains its configured routes; when it prices a plan arm it uses the
// same marginal USD as Auto. The credits control exercises the cold-write cap.
func TestCashCapPricesPlanAndCreditsInBothEngines(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{"auto", "table"} {
		for _, billing := range []string{"plan", "credits"} {
			t.Run(string(engine)+"/"+billing, func(t *testing.T) {
				in := baseInput(t)
				in.Catalog = testCatalog(t, func(m map[string]any) {
					m["rollout"] = map[string]any{"engine": engine, "state": "live"}
					a := m["models"].(map[string]any)["a"].(map[string]any)
					a["billing"], a["account"], a["input"] = billing, "plan-a", 1000000
				})
				in.Scope.Pin, in.Cost, in.Advice = nil, nil, definite(contract.TierLow)
				in.AllowedModels, in.InputTokens, in.View.MaxTokens = []string{"a"}, new(400), 32
				d := chooseTest(t, in)
				if d.Estimate == nil {
					t.Fatalf("no move estimate: %+v", d)
				}
				arm := d.Estimate.Cost.Move
				if billing == "plan" {
					if value(d.Selected).Model != "a" || !arm.Known || !arm.ColdWriteKnown || arm.HorizonUSD != 0 || arm.ColdWriteUSD != 0 {
						t.Fatalf("plan should pass cash cap: %v, %+v", d.Selected, arm)
					}
				} else if d.Selected != nil || !arm.overCap(in.Catalog.Policy().CashCapUSD) {
					t.Fatalf("credits should fail cash cap: %v, %+v", d.Selected, arm)
				}
			})
		}
	}
}

func TestWorkCatalogBillingDoesNotChangeChoices(t *testing.T) {
	raw, err := os.ReadFile("../../../../deploy/personal/work.example.json")
	if err != nil {
		t.Fatal(err)
	}
	work, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	var models map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(doc["models"], &models); err != nil {
		t.Fatal(err)
	}
	var allow []string
	for _, alias := range work.CandidateOrder() {
		m, _ := work.Model(alias)
		if m.Billing != "credits" {
			t.Fatalf("work model %s no longer bills per token", alias)
		}
		allow = append(allow, string(m.GatewayModel))
		delete(models[string(alias)], "billing")
	}
	doc["models"], err = json.Marshal(models)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	implicit, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []contract.Mode{"cost", "balanced", "quality"} {
		for _, tier := range tiers() {
			in := autoInput(t)
			in.Scope.Pin, in.Scope.Auto, in.Cost = nil, nil, nil
			in.Catalog, in.Mode, in.AllowedModels, in.Advice, in.InputTokens = work, mode, allow, definite(tier), new(1000)
			explicit := chooseTest(t, in)
			in.Catalog = implicit
			omitted := chooseTest(t, in)
			if explicit.Selected == nil || value(explicit.Selected) != value(omitted.Selected) || explicit.Outcome != omitted.Outcome || explicit.Reason != omitted.Reason || value(explicit.Estimate) != value(omitted.Estimate) || value(explicit.Auto.Pending).Change.Cat != value(omitted.Auto.Pending).Change.Cat {
				t.Fatalf("%s/%s: explicit credits %v, implicit credits %v", mode, tier, explicit.Selected, omitted.Selected)
			}
		}
	}
}

func TestPlanPreferenceIgnoresEquivalentBillingReload(t *testing.T) {
	for _, tc := range []struct {
		beforeExplicit, afterExplicit bool
		spelling                      billingFingerprint
	}{
		{true, false, explicitCredits},
		{false, false, currentSpelling},
		{false, true, currentSpelling},
	} {
		input := func(explicit bool) Input {
			return autoInput(t, func(m map[string]any) {
				models := m["models"].(map[string]any)
				if explicit {
					models["a"].(map[string]any)["billing"] = "credits"
				}
				b := models["b"].(map[string]any)
				b["billing"], b["account"] = "plan", "plan-b"
			})
		}
		before, after := input(tc.beforeExplicit), input(tc.afterExplicit)
		a := newAuto(before, false)
		// Simulate a reload from explicit credits, or a restart with a
		// spelling-sensitive hash written before billing normalization.
		old := a.catalogFingerprint(tc.spelling)
		after.Scope.Auto.Cat.Value = &old
		after.Scope.Auto.CE.Value = &contract.AutoChangeEvidence{N: 10, Mode: a.mode, Cat: old}
		after.Scope.Pend = map[string]contract.Pending{"older": {A: &contract.AutoPending{Change: &contract.AutoPendingChange{CE: 10, Mode: a.mode, Cat: old}}}}
		after.Scope.Vote.Dwell = 0
		after.Cost = nil
		d := chooseTest(t, after)
		assertRoute(t, d, "a", "medium", "dwell-held")
		if change := d.Auto.Pending.Change; change.CC != nil || change.Cat != old {
			t.Fatalf("equivalent billing changed evidence or reset the pending fence: %+v", change)
		}
		after.Scope.Pend = nil
		d = chooseTest(t, after)
		if change := d.Auto.Pending.Change; change.CC != nil || change.Cat != newAuto(after, false).fingerprint() {
			t.Fatalf("after the proposal drains, acknowledge the canonical catalog: %+v", change)
		}
	}
}

func TestAutoQualityHeadroomRequiresSupport(t *testing.T) {
	for _, tc := range []struct {
		name                string
		startup, planTarget bool
		advice              contract.Tier
		want                contract.CatalogName
		outcome             string
	}{
		{"retained plan at startup", true, false, contract.TierMedium, "a", "upgrade-pending"},
		{"headroom credit with support", false, false, contract.TierHigh, "b", "quality-headroom"},
		{"headroom plan without support", false, true, contract.TierMedium, "a", "upgrade-pending"},
		{"headroom plan with support", false, true, contract.TierHigh, "b", "quality-headroom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(m map[string]any) {
				m["baselineTier"] = "medium"
				models := m["models"].(map[string]any)
				a, b := models["a"].(map[string]any), models["b"].(map[string]any)
				a["capability"] = map[string]float64{"medium": 2, "xhigh": 2.5}
				b["capability"] = map[string]float64{"low": 2.5, "high": 3}
				if tc.planTarget {
					a["capability"] = map[string]float64{"medium": 2.5}
					b["billing"], b["account"] = "plan", "plan-b"
				} else {
					a["billing"], a["account"] = "plan", "plan-a"
				}
			})
			in.Mode, in.Cost, in.Advice = contract.ModeQuality, nil, definite(tc.advice)
			in.Scope.Auto.Demand, in.Scope.Auto.RoutedDemand = new(uint8(2)), new(2.0)
			if tc.startup {
				in.Scope.Auto = nil
				in.Scope.Vote.T = 0
			}
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.want || d.Outcome != tc.outcome {
				t.Fatalf("got %v / %s, want %s / %s", d.Selected, d.Outcome, tc.want, tc.outcome)
			}
		})
	}
}

func TestLegacyMixedBillingCanonicalizesBeforeReload(t *testing.T) {
	input := func(explicit bool) Input {
		return autoInput(t, func(m map[string]any) {
			models := m["models"].(map[string]any)
			models["a"].(map[string]any)["billing"] = "credits"
			if explicit {
				models["b"].(map[string]any)["billing"] = "credits"
			}
		})
	}
	before := input(false)
	a := newAuto(before, false)
	old := a.catalogFingerprint(currentSpelling)
	before.Scope.Auto.Cat.Value = &old
	before.Scope.Auto.CE.Value = &contract.AutoChangeEvidence{N: 10, Mode: a.mode, Cat: old}
	before.AllowedModels = []string{"a", "b"}
	before.HeldModels = map[string]time.Time{"b": before.Now.Add(time.Minute)}
	d := chooseTest(t, before)
	assertRoute(t, d, "a", "medium", "same-route")
	canonical := d.Auto.Pending.Change.Cat
	if canonical == old || d.Auto.Pending.Change.CC != nil {
		t.Fatalf("unchanged catalog with no live proposal should migrate to canonical: %+v", d.Auto.Pending.Change)
	}
	after := input(true)
	after.Scope.Auto.Cat.Value = &canonical // Settlement acknowledges the accepted proposal's catalog.
	d = chooseTest(t, after)
	if change := d.Auto.Pending.Change; change.CC != nil || change.Cat != canonical {
		t.Fatalf("spelling-only reload after successful migration created change evidence: %+v", change)
	}
}

func TestAutoPlanStartupStillFitsRisingDemand(t *testing.T) {
	for _, billing := range []string{"credits", "plan"} {
		in := autoInput(t, func(m map[string]any) {
			m["baselineTier"] = "medium"
			models := m["models"].(map[string]any)
			models["a"].(map[string]any)["capability"] = map[string]float64{"low": 1, "medium": 1, "high": 1, "xhigh": 1}
			b := models["b"].(map[string]any)
			b["billing"], b["account"] = billing, "mock-b"
		})
		in.Scope.Auto, in.Scope.Vote.T, in.Cost = nil, 0, nil
		in.Advice = answer(contract.TierMedium, contract.ActivityUncertain, .6, contract.TierProbabilities{Medium: .6, Low: .4})
		assertRoute(t, chooseTest(t, in), "b", "low", "startup")
	}
}

func TestAutoPlanPreferenceKeepsDwellAfterModeChange(t *testing.T) {
	in := autoInput(t, func(m map[string]any) {
		b := m["models"].(map[string]any)["b"].(map[string]any)
		b["billing"], b["account"] = "plan", "mock-plan"
	})
	in.Scope.Auto.Mode.Value, in.Cost = new(contract.ModeCost), nil
	in.Scope.Vote.Dwell = 0
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "dwell-held")
	if value(d.Auto.Pending.Change.CC) != contract.ChangeMode {
		t.Fatalf("blocked move should retain mode change evidence: %+v", d.Auto.Pending.Change)
	}
	in.Scope.Vote.Dwell = 8
	assertRoute(t, chooseTest(t, in), "b", "low", "prefer-plan")
}
