package policy

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

const sampleCatalog = `{
 "models":{
  "a":{"id":"claude-haiku-5-5","provider":"p","gateway_model":"a","input":1,"output":2,"cacheRead":0.5,"contextWindow":1000,"strength":1,"imageInput":true,"efforts":{"low":{},"medium":{},"high":{},"xhigh":{}}},
  "b":{"id":"b","provider":"p","gateway_model":"b","input":2,"output":4,"cacheRead":1,"contextWindow":1000,"strength":2,"efforts":{"low":{},"high":{}}},
  "c":{"id":"c","provider":"q","gateway_model":"c","input":3,"output":6,"cacheRead":1.5,"contextWindow":1000,"strength":3,"efforts":{"high":{}}},
  "stand":{"id":"stand","provider":"p","gateway_model":"stand","contextWindow":1000,"account":"account","efforts":{"low":{},"medium":{},"high":{},"xhigh":{}}}
 },
 "candidateOrder":["a","b","c","stand"],"aliasDefaults":{"router/auto":"a"},"baselineTier":"low",
 "routes":{"micro":{"model":"a","effort":"low"},"low":{"model":"a","effort":"medium"},"medium":{"model":"b","effort":"low"},"high":{"model":"b","effort":"high"}},
 "activities":{"ops":{"medium":{"model":"a","effort":"low"}},"code":{"low":{"model":"b","effort":"high"}},"docs":{"low":{"model":"a","effort":"low"}},"debug":{"high":{"model":"c","effort":"high"}}},
 "fallbacks":{"a":["stand"]}, "cache":{"mode":"explicit","effortScope":"shared"},
 "margin":{"balanced":0.125},"activityHorizonRequests":{"docs":3}
}`

func testCatalog(t *testing.T, changes func(map[string]any)) *catalog.Catalog {
	t.Helper()
	raw := []byte(sampleCatalog)
	if changes != nil {
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		changes(doc)
		var err error
		raw, err = json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
	}
	c, err := catalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func baseInput(t *testing.T) Input {
	t.Helper()
	return Input{Catalog: testCatalog(t, nil), Turn: turn.NewAsk, RequestedModel: "router/auto", AllowedModels: []string{"a", "b", "c", "stand"}, Now: time.UnixMilli(1000000),
		Scope: contract.ScopeSnapshot{N: new(uint64(3)), Pin: &contract.Pin{M: "a", E: "medium", D: "p", P: "p", Own: new(false), Tier: new(contract.TierLow)}, Vote: &contract.Vote{M: 1, T: 2}},
		Cost: func(CostInput) CostEstimate {
			return CostEstimate{Known: true, Stay: Arm{Known: true}, Move: Arm{Known: true}}
		},
	}
}
func answer(tier contract.Tier, act contract.Activity, conf float64, p contract.TierProbabilities) *contract.ClassifierRating {
	return &contract.ClassifierRating{Tier: tier, Act: act, Conf: contract.Probability(conf), P: p}
}
func chooseTest(t *testing.T, in Input) Decision {
	t.Helper()
	d, err := ChooseRoute(in)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
func assertRoute(t *testing.T, d Decision, model contract.CatalogName, effort contract.Effort, outcome string) {
	t.Helper()
	got := value(d.Selected)
	if got.Model != model || got.Effort != effort || d.Outcome != outcome {
		t.Fatalf("route = %+v (%s), want %s/%s (%s)", got, d.Outcome, model, effort, outcome)
	}
}

func TestKeywords(t *testing.T) {
	for _, tc := range []struct {
		prompt  string
		model   contract.CatalogName
		effort  contract.Effort
		outcome string
	}{
		{"MORETHINK go", "a", "high", "morethink"}, {"lessthink go", "a", "low", "lessthink"}, {"highthink", "b", "low", "highthink"},
		{"lowthink go", "a", "low", "lowthink"}, {"maxthink go", "b", "high", "maxthink"}, {"nothink go", "a", "low", "nothink"},
		{"nothink: go", "a", "medium", "same-tier"}, {"nothink\tgo", "a", "medium", "same-tier"}, {" nothink go", "a", "medium", "same-tier"},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			in := baseInput(t)
			in.Advice = answer("low", "uncertain", 1, contract.TierProbabilities{Low: 1})
			in.View.Messages = []protocol.Message{{Role: "user", Parts: []protocol.Part{{Kind: protocol.KindImage}, {Kind: protocol.KindText, Text: tc.prompt}}}}
			d := chooseTest(t, in)
			assertRoute(t, d, tc.model, tc.effort, tc.outcome)
			if d.Keyword != nil && (d.Vote != nil || !d.SuppressPolicy || d.Reason != contract.ReasonKeyword || d.Clock != 3) {
				t.Fatalf("keyword leaked policy state: %+v", d)
			}
		})
	}
	in := baseInput(t)
	in.RequestedModel = "router/pin-high"
	in.View.Messages = []protocol.Message{{Role: "user", Parts: []protocol.Part{{Kind: protocol.KindText, Text: "nothink"}}}}
	d := chooseTest(t, in)
	assertRoute(t, d, "b", "high", "pinned")
	if d.Keyword != nil || d.Reason != contract.ReasonPinModel {
		t.Fatalf("explicit pin lost: %+v", d)
	}
}

func TestModes(t *testing.T) {
	for _, tc := range []struct {
		mode                contract.Mode
		tier, model, effort string
	}{
		{"balanced", "micro", "a", "low"}, {"cost", "low", "a", "low"}, {"cost", "medium", "a", "medium"},
		{"cost", "high", "b", "low"}, {"quality", "low", "a", "high"}, {"quality", "medium", "b", "high"},
		{"quality", "high", "b", "high"},
	} {
		t.Run(string(tc.mode)+"/"+tc.tier, func(t *testing.T) {
			in := baseInput(t)
			in.Mode = tc.mode
			in.RequestedModel = "router/pin-" + tc.tier
			assertRoute(t, chooseTest(t, in), contract.CatalogName(tc.model), contract.Effort(tc.effort), "pinned")
		})
	}
	in := baseInput(t)
	in.Mode = "quality"
	in.Scope.Pin = nil
	in.Advice = answer("medium", "ops", 1, contract.TierProbabilities{Medium: 1})
	assertRoute(t, chooseTest(t, in), "a", "medium", "upgrade")
	in.Catalog = testCatalog(t, func(c map[string]any) {
		c["routes"].(map[string]any)["low"] = map[string]any{"model": "a", "effort": "xhigh"}
	})
	in.RequestedModel = "router/pin-low"
	assertRoute(t, chooseTest(t, in), "a", "xhigh", "pinned")
}

func TestVotesAndDwell(t *testing.T) {
	for _, tc := range []struct {
		name                string
		p                   contract.TierProbabilities
		tier                contract.Tier
		dwell               uint64
		completed, progress bool
		want                string
		target              contract.Tier
	}{
		{"upgrade at mass bar", contract.TierProbabilities{Medium: .75, Low: .25}, "medium", 0, false, false, "upgrade", "medium"},
		{"upgrade below mass bar", contract.TierProbabilities{Medium: .749, Low: .251}, "medium", 0, false, false, "upgrade-pending", "low"},
		{"downgrade one request short", contract.TierProbabilities{Micro: .9, Low: .1}, "micro", 7, true, false, "downgrade-held", "low"},
		{"downgrade at dwell", contract.TierProbabilities{Micro: .9, Low: .1}, "micro", 8, true, false, "downgrade", "micro"},
		{"downgrade without checkpoint", contract.TierProbabilities{Micro: .9, Low: .1}, "micro", 8, false, false, "downgrade-held", "low"},
		{"progress blocks downgrade", contract.TierProbabilities{Micro: .9, Low: .1}, "micro", 8, true, true, "downgrade-held", "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput(t)
			in.Advice = answer(tc.tier, "uncertain", 1, tc.p)
			in.Advice.Continuation = contract.Nullable[contract.Probability]{Present: true, Value: new(contract.Probability(.7))}
			in.Scope.Vote.Dwell = tc.dwell
			in.Scope.Vote.L = []contract.VoteEntry{{Tier: tc.tier, N: 1, K: 2}}
			in.CompletedSince, in.Progress = tc.completed, tc.progress
			d := chooseTest(t, in)
			if d.Outcome != tc.want || value(d.Selected).Tier != tc.target || d.Vote == nil || d.Vote.K != 2 || d.Vote.N != 3 || d.Count != 0 {
				t.Fatalf("decision = %+v, route = %+v", d, d.Selected)
			}
		})
	}
	in := baseInput(t)
	in.Scope.Pin = &contract.Pin{M: "b", E: "high", D: "p", P: "p", Own: new(false), Tier: new(contract.TierHigh)}
	in.Scope.Vote.L = []contract.VoteEntry{{Tier: "micro", N: 1, K: 2}}
	in.Advice = answer("micro", "uncertain", 1, contract.TierProbabilities{Micro: .8, Low: .1, High: .1})
	assertRoute(t, chooseTest(t, in), "a", "medium", "downgrade")
	in.Scope.Vote.L = append(in.Scope.Vote.L, contract.VoteEntry{Tier: "high", N: 2, K: 2})
	assertRoute(t, chooseTest(t, in), "b", "high", "downgrade-pending")
}

func TestGateReselection(t *testing.T) {
	in := baseInput(t)
	in.RequestedModel = "router/pin-high"
	in.View.HasImages = true
	assertRoute(t, chooseTest(t, in), "a", "medium", "pinned")
	in.Scope.Pin = nil
	assertRoute(t, chooseTest(t, in), "a", "low", "pinned")
	in.InputTokens = new(800)
	assertRoute(t, chooseTest(t, in), "a", "low", "pinned")
	in.View.MaxTokens = 1
	d := chooseTest(t, in)
	if d.Selected != nil || d.Reason != contract.ReasonGateRejected {
		t.Fatalf("full context must pass through: %+v", d)
	}
	in.InputTokens = new(0)
	in.AllowedModels = nil
	if d := chooseTest(t, in); d.Selected != nil || d.Reason != contract.ReasonGateRejected {
		t.Fatalf("empty allowed set must pass through: %+v", d)
	}
}

func TestHoldsAndOutage(t *testing.T) {
	in := baseInput(t)
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "no-advice")
	if d.Reason != contract.ReasonClassifierUnavailable {
		t.Fatal(d)
	}
	in.Advice = answer("low", "uncertain", 2, contract.TierProbabilities{Low: 1})
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
	d = chooseTest(t, in)
	assertRoute(t, d, "stand", "medium", "model-held")
	if d.Reason != contract.ReasonHold || d.Fallback != nil || d.CanVote {
		t.Fatal(d)
	}
	in.HeldAccounts = map[string]time.Time{"account": in.Now.Add(time.Second)}
	d = chooseTest(t, in)
	assertRoute(t, d, "b", "low", "model-held")
	in.AllowedModels = []string{"a", "stand"}
	if d = chooseTest(t, in); d.Selected != nil || d.Reason != contract.ReasonHold {
		t.Fatal(d)
	}
	in.AllowedModels = []string{"stand"}
	if d = chooseTest(t, in); d.Selected != nil || d.Reason != contract.ReasonClassifierUnavailable {
		t.Fatal(d)
	}
	in.AllowedModels = []string{"a", "stand"}
	in.HeldModels["a"] = in.Now
	if d = chooseTest(t, in); value(d.Selected).Model != "a" {
		t.Fatal(d)
	}
	in.Scope.Pin = nil
	in.Point = contract.ReasonNoScope
	if d = chooseTest(t, in); d.Selected != nil || d.Reason != contract.ReasonNoScope || d.Clock != 2 || d.CanVote {
		t.Fatal(d)
	}
}

func TestActivityMoves(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		act                   contract.Activity
		conf, tax             float64
		hold, same, completed bool
		measure               uint8
		model                 contract.CatalogName
		effort                contract.Effort
		outcome               string
	}{
		{"up during hold", "code", .75, 0, true, false, false, 1, "b", "high", "activity-up"},
		{"up lacks mass", "code", .74, 0, false, false, false, 1, "a", "medium", "activity-pending"},
		{"weaker during hold", "docs", 1, 0, true, false, false, 1, "a", "medium", "hold"},
		{"weaker during dwell", "docs", 1, 0, false, true, false, 1, "a", "medium", "downgrade-held"},
		{"weaker positive tax", "docs", 1, .01, false, false, false, 1, "a", "medium", "activity-pending"},
		{"weaker fresh history", "docs", 1, .01, false, false, false, 0, "a", "low", "activity-down"},
		{"weaker zero tax", "docs", 1, 0, false, true, true, 1, "a", "low", "activity-down"},
		{"weak label not accepted", "code", .5, 0, false, false, false, 1, "a", "medium", "same-tier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput(t)
			in.Advice = answer("low", tc.act, tc.conf, contract.TierProbabilities{Low: 1})
			in.Scope.Vote.M = tc.measure
			if tc.hold {
				in.Scope.Fail = &contract.Failure{Hold: 3}
			}
			if tc.same {
				in.Advice.Continuation = contract.Nullable[contract.Probability]{Present: true, Value: new(contract.Probability(1))}
			}
			in.Scope.Vote.Dwell = 8
			in.CompletedSince = tc.completed
			in.Cost = func(CostInput) CostEstimate { return CostEstimate{Known: true, DowngradeTaxUSD: tc.tax} }
			assertRoute(t, chooseTest(t, in), tc.model, tc.effort, tc.outcome)
		})
	}
}

func TestWeakerActivityWithUnknownCost(t *testing.T) {
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(d map[string]any) {
		delete(d["models"].(map[string]any)["a"].(map[string]any), "output")
	})
	in.Advice = answer("low", "docs", 1, contract.TierProbabilities{Low: 1})
	in.Cost = nil
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "activity-pending")
	if d.Reason != contract.ReasonCostUnknown {
		t.Fatalf("expected cost_unknown: %+v", d)
	}
}

func TestEscalationAndLateClock(t *testing.T) {
	in := baseInput(t)
	in.Turn, in.Point = turn.Continuation, contract.ReasonEscalation
	in.Failure = &turn.Failure{Signature: "a1", Index: 3}
	in.Cost = func(CostInput) CostEstimate {
		return CostEstimate{Known: true, Move: Arm{ColdWriteKnown: true, ColdWriteUSD: 2.01}}
	}
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "cash-gate")
	if d.Clock != 3 || d.Escalation == nil || !d.Escalation.Consumed || d.Escalation.Hold != 5 || d.Vote != nil {
		t.Fatalf("cash-gated escalation must still consume: %+v", d)
	}
	in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Second)}
	d = chooseTest(t, in)
	if d.Escalation == nil || d.Escalation.Consumed || d.Clock != 2 || d.Reason != contract.ReasonHold {
		t.Fatalf("held escalator consumed: %+v", d)
	}
	in.HeldModels = nil
	in.Scope.Pin.E = "xhigh"
	in.Scope.Pin.Tier = nil
	if d = chooseTest(t, in); d.Selected != nil || d.Reason != contract.ReasonGateRejected || d.Escalation.Consumed {
		t.Fatal(d)
	}
	in.Scope.Pin.E = "medium"
	in.Point = contract.ReasonLateRating
	in.Failure = nil
	in.Scope.Rate = &contract.Rate{N: 2, K: 2, T: new(uint64(2)), Tier: "medium", Act: "uncertain", Conf: 1, P: contract.TierProbabilities{Medium: 1}}
	in.Scope.Vote.L = []contract.VoteEntry{{Tier: "medium", N: 2, K: 2}}
	in.Cost = nil
	d = chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "upgrade-pending")
	if d.Clock != 2 || d.Vote != nil {
		t.Fatal(d)
	}
	in.Scope.Rate.T = nil
	in.Scope.Rate.N = 3
	in.Scope.Rate.Cont = new(contract.Probability(1))
	in.Scope.Rate.Phase = &contract.Phase{Choice: "execute", P: 1}
	d = chooseTest(t, in)
	assertRoute(t, d, "b", "low", "upgrade")
	if d.Clock != 3 || d.Vote == nil || d.Vote.N != 3 || d.Vote.K != 2 {
		t.Fatal(d)
	}
	in.Scope.Fail = &contract.Failure{Hold: 3}
	d = chooseTest(t, in)
	if d.Clock != 3 || d.Vote != nil || d.Outcome != "hold" {
		t.Fatal(d)
	}
}

func TestCrossProviderMoves(t *testing.T) {
	for _, tc := range []struct {
		name               string
		denied, open       bool
		move, support      float64
		known              bool
		stayCold, moveCold float64
		wantModel          contract.CatalogName
		wantOutcome        string
	}{
		{"denied", true, false, .5, .94, true, 0, 0, "a", "upgrade"},
		{"open loop even allowed", false, true, .5, .94, true, 0, 0, "a", "upgrade"},
		{"savings exceed margin", false, false, .8, .94, true, 0, 0, "c", "upgrade"},
		{"savings equal margin", false, false, .875, .94, true, 0, 0, "a", "margin-gate"},
		{"stronger unknown cost", false, false, 1, .89, false, 0, 0, "a", "upgrade-pending"},
		{"cold stay at cap", false, false, 1, .94, true, 2, 0, "c", "upgrade"},
		{"cold stay over cap", false, false, 1, .94, true, 2.001, 0, "c", "upgrade"},
		{"cold stay over cap with unknown move", false, false, 1, .90, false, 2.001, 0, "c", "upgrade"},
		{"cold move over cap", false, false, 1, .94, true, 0, 2.001, "a", "cash-gate"},
		{"both cold arms over cap", false, false, 1, .94, true, 2.001, 2.001, "a", "cash-gate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput(t)
			in.Advice = answer("high", "debug", 1, contract.TierProbabilities{High: contract.Probability(tc.support), Low: contract.Probability(1 - tc.support)})
			in.Scope.Vote.L = []contract.VoteEntry{{Tier: "high", N: 2, K: 2}}
			if tc.denied {
				in.DeniedPairs = []ProviderPair{{"p", "q"}}
			}
			if tc.open {
				in.Turn, in.Point = turn.Continuation, contract.ReasonLateRating
			}
			in.Cost = func(CostInput) CostEstimate {
				return CostEstimate{Known: tc.known, Stay: Arm{Known: tc.known, HorizonUSD: 1, ColdWriteKnown: true, ColdWriteUSD: tc.stayCold}, Move: Arm{Known: tc.known, HorizonUSD: tc.move, ColdWriteKnown: tc.known, ColdWriteUSD: tc.moveCold}}
			}
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.wantModel || d.Outcome != tc.wantOutcome {
				t.Fatalf("got %+v (%s), want %s (%s)", d.Selected, d.Outcome, tc.wantModel, tc.wantOutcome)
			}
			if !tc.known && (d.Reason != contract.ReasonCostUnknown || d.Estimate == nil || math.Abs(d.Estimate.Threshold-.90) > 1e-9) {
				t.Fatalf("expected maximum upgrade bar and cost_unknown: %+v", d)
			}
		})
	}
}

func TestMissingPinProvider(t *testing.T) {
	for _, tc := range []struct {
		activity    contract.Activity
		wantModel   contract.CatalogName
		wantEffort  contract.Effort
		wantOutcome string
	}{
		{"debug", "a", "low", "margin-gate"},
		{"uncertain", "b", "high", "upgrade"},
	} {
		t.Run(string(tc.activity), func(t *testing.T) {
			in := baseInput(t)
			in.Scope.Pin.M = "removed"
			in.Scope.Vote.L = []contract.VoteEntry{{Tier: "high", N: 2, K: 2}}
			in.Advice = answer("high", tc.activity, 1, contract.TierProbabilities{High: .94, Low: .06})
			in.Cost = func(CostInput) CostEstimate {
				return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 1}, Move: Arm{Known: true, HorizonUSD: .95}}
			}
			d := chooseTest(t, in)
			assertRoute(t, d, tc.wantModel, tc.wantEffort, tc.wantOutcome)
			if slices.Contains(d.Secondary, contract.ReasonGateRejected) != (tc.activity == "debug") {
				t.Fatalf("unexpected gate result: %+v", d)
			}
		})
	}
}

func TestDowngradeWithUnknownCost(t *testing.T) {
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(d map[string]any) {
		delete(d["models"].(map[string]any)["a"].(map[string]any), "output")
	})
	in.Scope.Pin.M, in.Scope.Pin.E, *in.Scope.Pin.Tier = "b", "low", contract.TierMedium
	in.Scope.Vote.L = []contract.VoteEntry{{Tier: "low", N: 2, K: 2}}
	in.Advice = answer("low", "uncertain", 1, contract.TierProbabilities{Low: .97, Medium: .03})
	in.Cost = nil
	d := chooseTest(t, in)
	assertRoute(t, d, "b", "low", "downgrade-pending")
	if d.Reason != contract.ReasonCostUnknown || d.Estimate == nil || math.Abs(d.Estimate.Threshold-.98) > 1e-9 {
		t.Fatalf("expected maximum downgrade bar and cost_unknown: %+v", d)
	}
}

func TestGatewaySwitchCost(t *testing.T) {
	for _, tc := range []struct {
		name, mode, scope     string
		tokens                int
		now                   time.Time
		recent                bool
		wantFirst, wantSteady float64
	}{
		{"warm partial prefix", "explicit", "shared", 100, time.UnixMilli(1000), true, .00008, .00006},
		{"cold effort identity", "explicit", "separate", 100, time.UnixMilli(1000), true, .00021, .00006},
		{"exact warm cutoff", "explicit", "shared", 100, time.UnixMilli(271000), true, .00021, .00006},
		{"cold at unknown observation time", "explicit", "shared", 100, time.UnixMilli(999), true, .00021, .00006},
		{"disabled cache", "disabled", "shared", 100, time.UnixMilli(1000), true, .00011, .00011},
		{"automatic cache without a read", "automatic", "shared", 100, time.UnixMilli(1000), false, .00011, .00006},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testCatalog(t, func(d map[string]any) { d["cache"] = map[string]any{"mode": tc.mode, "effortScope": tc.scope} })
			m, _ := c.Model("a")
			recent := contract.CacheObservation{At: 1000, Out: 5}
			if tc.recent {
				recent.Reads = 60
			}
			cache := map[string]contract.CacheObservation{CacheIdentity(m, "deploy", "medium", c.Cache()): recent}
			if tc.scope == "separate" {
				cache[CacheIdentity(m, "deploy", "high", c.Cache())] = contract.CacheObservation{At: 1000, Out: 5}
			}
			in := CostInput{Catalog: c, Stay: Selection{Alias: "a", Effort: "medium"}, Move: Selection{Alias: "a", Effort: "high"}, Tokens: tc.tokens, Horizon: 3, DowngradeHorizon: 2, Now: tc.now, Observations: cache, Outputs: map[string]contract.OutputObservation{OutputIdentity(m, "medium"): {Out: 5}}, Deployments: map[contract.CatalogName]string{"a": "deploy"}}
			est := GatewayCost(in)
			if !est.Known || math.Abs(est.Move.FirstUSD-tc.wantFirst) > 1e-12 || math.Abs(est.Move.SteadyUSD-tc.wantSteady) > 1e-12 || math.Abs(est.Move.HorizonUSD-tc.wantFirst-2*tc.wantSteady) > 1e-12 {
				t.Fatalf("wrong arm: %+v", est)
			}
			if tc.scope == "separate" && est.SwitchTaxUSD <= 0 {
				t.Fatalf("cold separate cache had no tax: %+v", est)
			}
		})
	}
}

func TestD66CostUsesEligibleFallback(t *testing.T) {
	in := baseInput(t)
	in.Scope.Pin = nil
	in.ReplayEffort = func(_ Input, d Decision) contract.Effort {
		if d.Fallback == nil {
			return d.Selected.Effort
		}
		return ""
	}
	in.Cost = func(c CostInput) CostEstimate {
		return CostEstimate{Move: Arm{Warm: c.ReplayEffort(c.Move, true) != ""}}
	}
	s := Selection{Alias: "a", Model: "a", Effort: contract.EffortLow, Domain: "p"}
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		t.Run(string(engine), func(t *testing.T) {
			in.HeldAccounts = nil
			if got := startDecision(in, false, engine).cost(s).Move; got.Warm {
				t.Fatal("did not account for an eligible incompatible fallback")
			}
			in.HeldAccounts = map[string]time.Time{"account": in.Now.Add(time.Minute)}
			if got := startDecision(in, false, engine).cost(s).Move; !got.Warm {
				t.Fatal("held fallback prevented replay pricing")
			}
		})
	}
}

func TestD66AutoForcedEscalationRanksReplayedEffort(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) {
		models := doc["models"].(map[string]any)
		models["b"].(map[string]any)["capability"] = map[string]any{"low": .5, "high": 3}
		models["stand"].(map[string]any)["capability"] = map[string]any{"low": 2}
	})
	in.AllowedModels = []string{"b", "stand"} // Incumbent a is no longer eligible.
	in.Turn, in.Point = turn.Continuation, contract.ReasonLateRating
	in.Scope.Rate = &contract.Rate{N: 10, K: 2, Tier: "low", Act: "ops", Conf: 1, P: contract.TierProbabilities{Low: 1}, Obs: new(uint64(9))}
	in.Failure = &turn.Failure{Signature: "ab", Index: 2}
	in.Cost = func(c CostInput) CostEstimate {
		move := Arm{Known: true, HorizonUSD: 2}
		if c.Move.Alias == "b" {
			move.HorizonUSD = 1
		}
		return CostEstimate{Move: move, Stay: Arm{Known: true}, Known: true}
	}
	in.ReplayEffort = func(_ Input, d Decision) contract.Effort {
		if d.Selected.Alias == "b" {
			return contract.EffortLow
		}
		return ""
	}
	got := chooseTest(t, in)
	if s := value(got.Selected); s.Model != "stand" || s.Effort != contract.EffortLow || got.Auto.EscalationSelection != AutoStronger {
		t.Fatalf("forced escalation ranked the weaker replay pair first: route=%+v decision=%+v", s, got)
	}
}

func TestD66AutoHeldPlanPressureRespectsReplayedCeiling(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) {
		doc["policy"] = map[string]any{"effortCeiling": "low"}
		models := doc["models"].(map[string]any)
		a, b := models["a"].(map[string]any), models["b"].(map[string]any)
		a["billing"], a["account"], a["capability"] = "plan", "plan-a", map[string]any{"low": 2, "high": 2}
		b["billing"], b["account"] = "plan", "plan-b"
		models["stand"].(map[string]any)["capability"] = map[string]any{"low": 2}
	})
	in.AllowedModels = []string{"a", "b", "stand"}
	in.HeldAccounts = map[string]time.Time{"plan-a": in.Now.Add(time.Minute)}
	in.ReplayEffort = func(in Input, d Decision) contract.Effort {
		if d.Selected.Alias == "a" && !in.HeldAccounts["plan-a"].After(in.Now) {
			return contract.EffortHigh
		}
		return ""
	}
	a := newAuto(in, true)
	a.incumbentRoute()
	for _, limited := range []bool{true, false} {
		choice, preference := preferredTarget(a.candidates(false, limited), 2, contract.ModeBalanced, false, false)
		wantAlias, wantPreference := contract.CatalogName("stand"), "plan-pressure"
		if limited {
			wantAlias, wantPreference = "b", "prefer-plan"
		}
		if choice == nil || choice.route.Alias != wantAlias || preference != wantPreference {
			t.Fatalf("ceiling=%t: chosen %+v with %s; want %s with %s", limited, choice, preference, wantAlias, wantPreference)
		}
	}
}

func TestD66AutoCeilingUsesReplayedEffort(t *testing.T) {
	in := autoInput(t, func(doc map[string]any) { doc["policy"] = map[string]any{"effortCeiling": "low"} })
	in.ReplayEffort = func(_ Input, d Decision) contract.Effort {
		if d.Selected.Alias == "b" && d.Selected.Effort == contract.EffortLow {
			return contract.EffortHigh
		}
		return ""
	}
	a := newAuto(in, true)
	find := func(limit bool) bool {
		return slices.ContainsFunc(a.candidates(false, limit), func(c autoCandidate) bool {
			return c.route.Alias == "b" && c.route.Effort == contract.EffortLow
		})
	}
	if find(true) || !find(false) {
		t.Fatal("low proposal that replays high must be excluded only when the ceiling applies")
	}
}

func TestD66CostSeparatesLegacyAndReplayCache(t *testing.T) {
	c := testCatalog(t, func(d map[string]any) {
		m := d["models"].(map[string]any)["a"].(map[string]any)
		m["provider"], m["id"], m["input"] = "anthropic", "claude-opus-5-5", 4.0
		delete(d, "fallbacks")
	})
	m, _ := c.Model("a")
	cache := c.CacheFor("a")
	legacy := EffectiveEffortCache(m, cache, false)
	now := time.UnixMilli(1000)
	obs := contract.CacheObservation{At: 1000, Reads: 250000, Out: 5}
	in := CostInput{
		Catalog: c, Stay: Selection{Alias: "a", Effort: "low"}, Move: Selection{Alias: "a", Effort: "high"},
		Tokens: 300000, Horizon: 3, Now: now, Observations: map[string]contract.CacheObservation{
			CacheIdentity(m, "", "low", legacy): obs,
			CacheIdentity(m, "", "low", cache):  obs,
		}, Outputs: map[string]contract.OutputObservation{
			OutputIdentity(m, "low"):  {At: 1000, Out: 100},
			OutputIdentity(m, "high"): {At: 1000, Out: 1100},
		},
	}
	cold := GatewayCost(in)
	if !cold.Stay.Warm || cold.Move.Warm || !cold.Move.overCap(2) {
		t.Fatalf("legacy high effort borrowed a warm low/replay observation or skipped the cap: %+v", cold)
	}
	in.ReplayEffort = func(s Selection, _ bool) contract.Effort { return s.Effort }
	warm := GatewayCost(in)
	if !warm.Stay.Warm || !warm.Move.Warm || warm.Move.ColdWriteKnown {
		t.Fatalf("D66 route did not use the shared replay observation: %+v", warm)
	}
	if math.Abs(warm.SwitchTaxUSD-0.002) > 1e-12 || math.Abs(warm.Move.FirstUSD-warm.Stay.FirstUSD-0.002) > 1e-12 {
		t.Fatalf("shared cache dropped the output cost difference or switch tax: %+v", warm)
	}
	in.ReplayEffort = func(Selection, bool) contract.Effort { return contract.EffortLow }
	deferred := GatewayCost(in)
	if !deferred.Move.Warm || deferred.Move.FirstUSD != deferred.Stay.FirstUSD || deferred.SwitchTaxUSD != 0 {
		t.Fatalf("deferred high proposal was not priced using the replayed low effort: %+v", deferred)
	}
}

func TestTieredPricesAndUnknownCost(t *testing.T) {
	c := testCatalog(t, func(d map[string]any) {
		m := d["models"].(map[string]any)["a"].(map[string]any)
		m["longContext"] = map[string]any{"above": 100, "multiplier": 2}
		m["offPeak"] = map[string]any{"multiplier": .5, "peakDays": []int{1}, "peakHoursUtc": [][]int{{8, 16}}}
	})
	m, _ := c.Model("a")
	s := Selection{Alias: "a", Effort: "low"}
	in := CostInput{Catalog: c, Stay: s, Move: s, Tokens: 101, Horizon: 1, Now: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}
	key := CacheIdentity(m, "", "low", c.Cache())
	in.Observations = map[string]contract.CacheObservation{key: {Out: 5}}
	in.Outputs = map[string]contract.OutputObservation{OutputIdentity(m, "low"): {Out: 5}}
	peak := GatewayCost(in)
	in.Now = in.Now.Add(10 * time.Hour)
	off := GatewayCost(in)
	if !peak.Known || !off.Known || math.Abs(peak.Move.FirstUSD-.000424) > 1e-12 || math.Abs(off.Move.FirstUSD-.000212) > 1e-12 || peak.Move.FirstUSD != peak.Move.HorizonUSD {
		t.Fatalf("peak %+v off peak %+v", peak, off)
	}
	in.Move.Alias = "stand"
	if x := GatewayCost(in); x.Known || x.Move.ColdWriteKnown {
		t.Fatal(x)
	}
	in.Move = s
	in.Observations = nil
	if x := GatewayCost(in); !x.Known || !x.Move.ColdWriteKnown || !x.Move.Estimated || x.Stay.Estimated {
		t.Fatal(x)
	}
}

func TestUnsupportedEngine(t *testing.T) {
	in := baseInput(t)
	in.Catalog = nil
	if _, err := ChooseRoute(in); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestInLoopMoveBarAndDomain(t *testing.T) {
	for _, tc := range []struct {
		mass    contract.Probability
		domain  string
		model   contract.CatalogName
		outcome string
	}{
		{.849, "p", "a", "in-loop-pending"}, {.85, "p", "b", "upgrade"}, {.85, "previous-domain", "", "gate-rejected"},
	} {
		in := baseInput(t)
		in.Turn, in.Point = turn.Continuation, contract.ReasonLateRating
		in.Scope.Pin.D = tc.domain
		in.Scope.Vote.L = []contract.VoteEntry{{Tier: "medium", N: 1, K: 2}}
		in.Scope.Rate = &contract.Rate{N: 3, K: 2, Tier: "medium", Act: "uncertain", Conf: 1, P: contract.TierProbabilities{Medium: tc.mass, Low: 1 - tc.mass}}
		d := chooseTest(t, in)
		if value(d.Selected).Model != tc.model || d.Outcome != tc.outcome {
			t.Fatalf("case %+v: got %+v (%s)", tc, d.Selected, d.Outcome)
		}
	}
}

func TestAliasModePrecedence(t *testing.T) {
	in := baseInput(t)
	in.Scope.Pin = nil
	in.RequestedModel = "router/auto-cost"
	in.Scope.Vote.M = 0
	in.Mode = contract.ModeQuality
	in.Advice = answer("medium", "uncertain", 1, contract.TierProbabilities{Medium: 1})
	assertRoute(t, chooseTest(t, in), "a", "medium", "upgrade")
	in.RequestedModel = "router/auto-quality"
	in.Mode = contract.ModeCost
	assertRoute(t, chooseTest(t, in), "b", "high", "upgrade")
}

func TestStatelessRatingUsesFreshBarWithoutStaging(t *testing.T) {
	for _, reason := range []contract.Reason{contract.ReasonNoScope, contract.ReasonNewAsk} {
		t.Run(string(reason), func(t *testing.T) {
			in := baseInput(t)
			in.Scope = contract.ScopeSnapshot{}
			if reason == contract.ReasonNewAsk {
				in.Scope.N = new(uint64(1))
			}
			in.Point = reason
			in.Cost = nil
			in.Advice = answer("medium", "uncertain", 1, contract.TierProbabilities{Medium: .75, Low: .25})
			d := chooseTest(t, in)
			assertRoute(t, d, "b", "low", "upgrade")
			if d.Reason != reason || slices.Contains(d.Secondary, contract.ReasonCostUnknown) || d.Estimate == nil || d.Estimate.Threshold != .75 {
				t.Fatalf("expected the base bar without cost_unknown: %+v", d)
			}
			if reason == contract.ReasonNoScope && (d.Vote != nil || d.CanVote || d.Clock != 0) {
				t.Fatalf("stateless proposal contains a state mutation: %+v", d)
			}
			if reason == contract.ReasonNewAsk && (d.Vote == nil || !d.CanVote) {
				t.Fatalf("first scoped proposal did not stage a vote: %+v", d)
			}
		})
	}
}

func TestNoPinDoesNotRequireCrossProviderMargin(t *testing.T) {
	in := baseInput(t)
	in.Scope.Pin = nil
	in.Scope.Vote.M = 0
	in.Cost = nil
	in.Catalog = testCatalog(t, func(d map[string]any) {
		d["baselineTier"] = "high"
		d["routes"].(map[string]any)["micro"] = map[string]any{"model": "c", "effort": "high"}
		delete(d["models"].(map[string]any)["c"].(map[string]any), "output")
	})
	in.Advice = answer("micro", "uncertain", 1, contract.TierProbabilities{Micro: .90, High: .10})
	d := chooseTest(t, in)
	assertRoute(t, d, "c", "high", "downgrade")
	if !slices.Contains(d.Secondary, contract.ReasonCostUnknown) || d.Estimate == nil || d.Estimate.Threshold != .90 {
		t.Fatalf("expected no margin with a zero switch tax and missing output price: %+v", d)
	}
}

func TestNoScopeMissingTargetPrice(t *testing.T) {
	in := baseInput(t)
	in.Scope = contract.ScopeSnapshot{}
	in.Point = contract.ReasonNoScope
	in.Cost = nil
	in.Catalog = testCatalog(t, func(d map[string]any) {
		delete(d["models"].(map[string]any)["b"].(map[string]any), "input")
	})
	in.Advice = answer("medium", "uncertain", 1, contract.TierProbabilities{Medium: .75, Low: .25})
	d := chooseTest(t, in)
	assertRoute(t, d, "b", "low", "upgrade")
	if d.Reason != contract.ReasonNoScope || !slices.Contains(d.Secondary, contract.ReasonCostUnknown) {
		t.Fatalf("expected no_scope with secondary cost_unknown: %+v", d)
	}
}

func TestStrongerCheaperCrossProviderLateral(t *testing.T) {
	for _, tc := range []struct {
		name    string
		vote    contract.Tier
		above   contract.Probability
		model   contract.CatalogName
		effort  contract.Effort
		outcome string
	}{
		{"votes at incumbent", "low", .9, "a", "medium", "upgrade-pending"},
		{"insufficient directional mass", "medium", .74, "a", "medium", "upgrade-pending"},
		{"vote and mass pass", "medium", .75, "c", "high", "activity-up"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput(t)
			in.Catalog = testCatalog(t, func(d map[string]any) {
				d["activities"].(map[string]any)["code"] = map[string]any{"low": map[string]any{"model": "c", "effort": "high"}}
			})
			in.Advice = answer("uncertain", "code", 1, contract.TierProbabilities{Medium: tc.above, Low: 1 - tc.above})
			in.Scope.Vote.L = []contract.VoteEntry{{Tier: tc.vote, N: 1, K: 2}, {Tier: tc.vote, N: 2, K: 2}}
			in.Cost = func(CostInput) CostEstimate {
				return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 1}, Move: Arm{Known: true, HorizonUSD: .5}}
			}
			assertRoute(t, chooseTest(t, in), tc.model, tc.effort, tc.outcome)
		})
	}
}

func TestDowngradeToStrongerCrossProviderModel(t *testing.T) {
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(d map[string]any) {
		d["routes"].(map[string]any)["micro"] = map[string]any{"model": "c", "effort": "high"}
	})
	in.Scope.Vote.L = []contract.VoteEntry{{Tier: "micro", N: 2, K: 2}}
	in.Advice = answer("micro", "uncertain", 1, contract.TierProbabilities{Micro: 1})
	in.Cost = func(CostInput) CostEstimate {
		return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 1}, Move: Arm{Known: true, HorizonUSD: .5}}
	}
	assertRoute(t, chooseTest(t, in), "c", "high", "downgrade")
}

func TestDowngradeGateRetainsUnknownLandingCause(t *testing.T) {
	in := baseInput(t)
	in.Scope.Pin.M, in.Scope.Pin.E, *in.Scope.Pin.Tier = "b", "high", contract.TierHigh
	in.AllowedModels = []string{"b"}
	in.Catalog = testCatalog(t, func(d map[string]any) {
		d["routes"].(map[string]any)["micro"] = map[string]any{"model": "stand", "effort": "medium"}
	})
	in.Scope.Vote.L = []contract.VoteEntry{{Tier: "micro", N: 2, K: 2}}
	in.Advice = answer("micro", "uncertain", 1, contract.TierProbabilities{Micro: .95, Low: .04, High: .01})
	in.Cost = nil
	d := chooseTest(t, in)
	assertRoute(t, d, "b", "high", "downgrade")
	if !slices.Contains(d.Secondary, contract.ReasonGateRejected) || !slices.Contains(d.Secondary, contract.ReasonCostUnknown) {
		t.Fatalf("expected gate_rejected and cost_unknown: %+v", d)
	}
}
