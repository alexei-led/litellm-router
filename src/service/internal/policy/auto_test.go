package policy

import (
	"encoding/json"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func autoInput(t *testing.T, edit ...func(map[string]any)) Input {
	t.Helper()
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(m map[string]any) {
		m["rollout"] = map[string]any{"engine": "auto", "state": "live"}
		m["activityRouting"] = "on"
		m["aliasDefaults"] = map[string]string{"router/auto": "a", "router/pin-high": "a"}
		models := m["models"].(map[string]any)
		models["a"].(map[string]any)["capability"] = map[string]any{"low": 0, "medium": 1, "high": 1.5, "xhigh": 2}
		models["b"].(map[string]any)["capability"] = map[string]any{"low": 2, "high": 3}
		models["c"].(map[string]any)["capability"] = map[string]any{"high": 3}
		for _, f := range edit {
			f(m)
		}
	})
	in.AllowedModels = []string{"a", "b"}
	in.Scope.N = new(uint64(11))
	in.Scope.Vote = &contract.Vote{M: 1, T: 10, Dwell: 8}
	in.Scope.Auto = &contract.AutoState{Demand: new(uint8(1)), RoutedDemand: new(1.0)}
	in.Advice = definite(contract.TierLow)
	return in
}

func definite(t contract.Tier) *contract.ClassifierRating {
	p := contract.TierProbabilities{}
	switch t {
	case contract.TierMicro:
		p.Micro = 1
	case contract.TierLow:
		p.Low = 1
	case contract.TierMedium:
		p.Medium = 1
	case contract.TierHigh:
		p.High = 1
	default:
		p.Uncertain = 1
	}
	return answer(t, contract.ActivityUncertain, 1, p)
}

// Contract §10 and AD-63: exact capability, clamped modes, and deterministic ties.
func TestAutoRequirementAndOrdering(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mode   contract.Mode
		raw    uint8
		pin    contract.Effort
		allow  []string
		model  contract.CatalogName
		effort contract.Effort
		level  float64
	}{
		{"exact capability", contract.ModeBalanced, 1, "medium", []string{"a", "b"}, "a", "medium", 1},
		{"upper clamp", contract.ModeQuality, 3, "high", []string{"b"}, "b", "high", 3},
		{"lower clamp", contract.ModeCost, 0, "low", []string{"a"}, "a", "low", 0},
		{"incumbent wins", contract.ModeBalanced, 1, "xhigh", []string{"a", "b"}, "a", "xhigh", 1},
		{"lower capability wins", contract.ModeQuality, 1, "low", []string{"a", "b"}, "a", "high", 1.5},
		{"catalog order wins", contract.ModeBalanced, 2, "low", []string{"a", "b"}, "a", "xhigh", 2},
		{"strongest below demand", contract.ModeBalanced, 3, "low", []string{"a"}, "a", "xhigh", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			in.Mode = tc.mode
			in.AllowedModels = tc.allow
			in.Scope.Pin.E = contract.StateEffort(tc.pin)
			if tc.name == "upper clamp" {
				in.Scope.Pin.M = "b"
			}
			in.Scope.Auto.Demand = &tc.raw
			in.Scope.Auto.RoutedDemand = new(float64(tc.raw))
			in.Scope.Auto.FB.Value = new(uint64(10))
			in.Advice = definite(tiers()[tc.raw])
			d := chooseTest(t, in)
			if d.Auto.Requirement != tc.level || value(d.Selected).Model != tc.model || value(d.Selected).Effort != tc.effort {
				t.Fatalf("got %v at %g, want %s/%s at %g", d.Selected, d.Auto.Requirement, tc.model, contract.StateEffort(tc.effort), tc.level)
			}
		})
	}
}

func TestAutoUnknownAndEligibility(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(*Input)
		model  contract.CatalogName
		reason contract.Reason
	}{
		{"all unknown", func(i *Input) { i.Cost = func(CostInput) CostEstimate { return CostEstimate{} } }, "a", contract.ReasonCostUnknown},
		{"known wins", func(i *Input) {
			i.Cost = func(x CostInput) CostEstimate { return CostEstimate{Move: Arm{Known: x.Move.Alias == "b"}} }
			i.Scope.Auto.FB.Value = new(uint64(1))
		}, "b", contract.ReasonNewAsk},
		{"no allowlist", func(i *Input) { i.AllowedModels = nil }, "", contract.ReasonGateRejected},
		{"held account", func(i *Input) {
			i.Scope.Pin.M = "stand"
			i.AllowedModels = []string{"stand"}
			i.HeldAccounts = map[string]time.Time{"account": i.Now.Add(time.Second)}
		}, "", contract.ReasonHold},
		{"expired hold", func(i *Input) { i.HeldModels = map[string]time.Time{"a": i.Now} }, "a", contract.ReasonNewAsk},
		{"held winner", func(i *Input) { i.HeldModels = map[string]time.Time{"a": i.Now.Add(time.Second)} }, "b", contract.ReasonHold},
		{"context overflow", func(i *Input) { i.InputTokens = new(800); i.View.MaxTokens = 1 }, "", contract.ReasonGateRejected},
		{"images", func(i *Input) { i.View.HasImages = true; i.AllowedModels = []string{"b"} }, "", contract.ReasonGateRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			tc.edit(&in)
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.model || d.Reason != tc.reason {
				t.Fatalf("got %v %s (%s), want %s %s", d.Selected, d.Reason, d.Outcome, tc.model, tc.reason)
			}
		})
	}
}

func TestAutoCashCap(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stay, move float64
		outcome    string
		model      contract.CatalogName
	}{
		{"move above cap", 0, 2.1, "cash-gate", "a"},
		{"stay above cap", 2.1, 2, "reentry", "b"},
		{"both above cap", 2.1, 2.1, "cash-gate", "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			in.Scope.Auto.FB.Value = new(uint64(7))
			in.Cost = func(x CostInput) CostEstimate {
				h, cold := 10.0, tc.stay
				if x.Move.Alias == "b" {
					h, cold = 1, tc.move
				}
				return CostEstimate{Known: true, Stay: Arm{Known: true, ColdWriteKnown: true, ColdWriteUSD: tc.stay, HorizonUSD: 10}, Move: Arm{Known: true, ColdWriteKnown: true, ColdWriteUSD: cold, HorizonUSD: h}}
			}
			d := chooseTest(t, in)
			assertRoute(t, d, tc.model, map[contract.CatalogName]contract.Effort{"a": "medium", "b": "low"}[tc.model], tc.outcome)
			if (value(d.Auto.Pending).Accept != nil) != (tc.model == "b") {
				t.Fatalf("unexpected demand acceptance: %+v", d.Auto.Pending)
			}
		})
	}
}

func TestAutoRawDemandAndAcceptedDemand(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tier     contract.Tier
		prior    []contract.VoteEntry
		measured uint8
		want     uint8
		outcome  string
	}{
		{"same-tier still votes", "low", nil, 1, 1, "same-demand"},
		{"streak short", "medium", nil, 1, 1, "upgrade-pending"},
		{"trailing vote", "medium", []contract.VoteEntry{{Tier: "medium", N: 10, K: 2}}, 1, 2, "upgrade"},
		{"fresh one vote", "medium", nil, 0, 2, "upgrade"},
		{"jump", "high", nil, 1, 3, "jump"},
		{"downgrade", "micro", []contract.VoteEntry{{Tier: "micro", N: 10, K: 2}}, 1, 0, "downgrade"},
		{"uncertain", "uncertain", nil, 1, 1, "uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			in.Scope.Vote.M = tc.measured
			in.Scope.Vote.L = tc.prior
			in.Advice = definite(tc.tier)
			d := chooseTest(t, in)
			if d.Auto.Demand != tc.want || d.Auto.DemandOutcome != tc.outcome || d.Clock != 11 || (d.Vote != nil) != tc.tier.IsRated() {
				t.Fatalf("got %+v %+v", d, d.Auto)
			}
			p := value(d.Auto.Pending)
			if tc.want != 1 && (value(p.N) != 11 || value(p.Demand) != tc.want || value(p.DemandCause) != contract.DemandClassifier) {
				t.Fatalf("bad staged demand %+v", p)
			}
		})
	}
}

// Contract §7.3: late review uses the next clock and originating cap; an
// already-counted new ask reuses its clock, stored mass and existing vote.
func TestAutoLateRating(t *testing.T) {
	for _, tc := range []struct {
		name      string
		clock     *uint64
		count     int
		phase     contract.PhaseChoice
		vote      bool
		wantClock uint64
		level     float64
	}{
		{"unchanged snapshot", nil, 1, contract.PhaseExecute, true, 11, .5},
		{"advanced snapshot", nil, 2, "", true, 11, 1},
		{"late ask", new(uint64(7)), 1, contract.PhaseExecute, false, 7, .5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			in.Point = contract.ReasonLateRating
			in.Turn = turn.Continuation
			in.View.Messages = make([]protocol.Message, tc.count)
			in.Scope.Rate = &contract.Rate{N: 9, K: 5, T: tc.clock, Obs: new(uint64(1)), Tier: "low", Act: "ops", Conf: 1, P: contract.TierProbabilities{Low: 1}, Phase: &contract.Phase{Choice: "execute", P: 1}}
			d := chooseTest(t, in)
			if d.Clock != tc.wantClock || (d.Vote != nil) != tc.vote || d.VoteCap != 5 || d.Auto.Advice.Phase != tc.phase || d.Auto.Requirement != tc.level {
				t.Fatalf("got %+v %+v", d, d.Auto)
			}
		})
	}
}

func TestAutoEscalationAndHeadroom(t *testing.T) {
	for _, tc := range []struct {
		name       string
		edit       func(*Input)
		outcome    string
		escalation bool
		selection  AutoEscalationSelection
		want       uint8
	}{
		{"fresh index", func(i *Input) { i.Scope.Fail = &contract.Failure{Esc: new("ab"), Idx: new(uint64(1))} }, "escalation", true, AutoStronger, 2},
		{"repeated index", func(i *Input) { i.Scope.Fail = &contract.Failure{Esc: new("ab"), Idx: new(uint64(2))} }, "same-route", false, "", 1},
		{"at ceiling", func(i *Input) {
			i.Scope.Pin.M = "b"
			i.Scope.Pin.E = "high"
			i.Scope.Auto.Demand = new(uint8(3))
			i.Scope.Auto.RoutedDemand = new(3.0)
		}, "escalation-exhausted", true, AutoExhausted, 3},
		{"headroom retry", func(i *Input) { i.Failure = nil; i.Scope.Auto.Headroom = new(true) }, "escalation", false, AutoStronger, 1},
		{"review consumes", func(i *Input) {
			i.Turn = turn.Continuation
			i.Point = contract.ReasonLateRating
			i.Scope.Rate = &contract.Rate{N: 10, K: 2, Tier: "low", Act: "ops", Conf: 1, P: contract.TierProbabilities{Low: 1}}
		}, "escalation", true, AutoStronger, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			in.Failure = &turn.Failure{Signature: "ab", Index: 2}
			tc.edit(&in)
			d := chooseTest(t, in)
			if d.Outcome != tc.outcome || (d.Escalation != nil) != tc.escalation || d.Auto.EscalationSelection != tc.selection || d.Auto.Demand != tc.want {
				t.Fatalf("got %+v %+v", d, d.Auto)
			}
			if e := d.Escalation; e != nil && (!e.Consumed || e.Hold != d.Clock+2 || value(e.Failure.Index) != 2 || d.Vote != nil) {
				t.Fatalf("incorrect escalation %+v", e)
			}
		})
	}
	in := autoInput(t)
	in.Failure = &turn.Failure{Signature: "ab", Index: 2}
	in.Turn = turn.Continuation
	d, err := ContinueRoute(in)
	if err != nil || d.Escalation != nil || d.Clock != 10 || d.Auto.Pending != nil {
		t.Fatalf("plain continuation: %+v, %v", d, err)
	}
}

func TestAutoCatalogEvidence(t *testing.T) {
	in := autoInput(t)
	cat := chooseTest(t, in).Auto.Pending.Change.Cat
	slices.Reverse(in.AllowedModels)
	in.AllowedModels = append(in.AllowedModels, "non-catalog", "a")
	in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Second)}
	in.Scope.Cache = map[string]contract.CacheObservation{"a": {At: 1, Out: 1000}}
	if got := chooseTest(t, in).Auto.Pending.Change.Cat; got != cat {
		t.Fatalf("non-semantic input changed fingerprint: %s vs %s", got, cat)
	}
	for _, edit := range []func(map[string]any){
		func(m map[string]any) { m["policy"] = map[string]any{"upgradeVotes": 3} },
		func(m map[string]any) { m["models"].(map[string]any)["b"].(map[string]any)["input"] = 20 },
		func(m map[string]any) { m["candidateOrder"] = []string{"b", "a", "c", "stand"} },
	} {
		changed := autoInput(t, edit)
		if got := chooseTest(t, changed).Auto.Pending.Change.Cat; got == cat {
			t.Fatal("catalog edit failed to change fingerprint")
		}
	}
}

func TestAutoActivityAndInitialization(t *testing.T) {
	in := autoInput(t, func(m map[string]any) {
		m["models"].(map[string]any)["a"].(map[string]any)["capability"] = map[string]any{"medium": map[string]float64{"default": 1, "docs": 1.5}}
	})
	in.Scope.Auto = &contract.AutoState{Act: new("docs"), BE: new(true)}
	in.Scope.Vote.Route = &contract.VoteRoute{Model: "a", Effort: "medium"}
	in.Scope.Pin = nil
	in.Point = contract.ReasonLineageReset
	d := chooseTest(t, in)
	if d.Auto.BaselineDemand != 1 || value(d.Auto.IncumbentCapability) != 1.5 || d.Activity != "docs" || d.Auto.Requirement != 1 {
		t.Fatalf("lineage reset: %+v %+v", d, d.Auto)
	}
	in.Point = contract.ReasonNewAsk
	in.Auto.DefaultEffort = "medium"
	in.Advice.Act = "ops"
	in.Advice.Phase = contract.Nullable[contract.Phase]{Present: true, Value: &contract.Phase{Choice: "execute", P: 1}}
	d = chooseTest(t, in)
	if d.Activity != "ops" || value(d.Auto.IncumbentCapability) != 1 || d.Auto.Requirement != .5 {
		t.Fatalf("default effort and execute: %+v %+v", d, d.Auto)
	}
	in.Turn = turn.Continuation
	in.View.Messages = []protocol.Message{
		{Parts: []protocol.Part{{Kind: protocol.KindToolUse, Act: protocol.ActCode}}},
		{Parts: []protocol.Part{{Kind: protocol.KindToolUse, Act: protocol.ActOps}, {Kind: protocol.KindToolUse, Act: protocol.ActDocs}}},
	}
	in.Auto.ObservationStart = 1
	if got := PrepareAutoBegin(in).ToolActivity; got != contract.ActivityDocs {
		t.Fatalf("tool activity %s", got)
	}
	in.Auto.ObservationStart = 0
	if got := PrepareAutoBegin(in).ToolActivity; got != contract.ActivityCode {
		t.Fatalf("tool activity %s", got)
	}
}

func TestAutoTemporarySelectionAndReuse(t *testing.T) {
	in := autoInput(t, func(m map[string]any) {
		m["fallbacks"].(map[string]any)["b"] = []string{"stand"}
	})
	in.AllowedModels = append(in.AllowedModels, "stand")
	in.Mode = contract.ModeCost
	in.RequestedModel = "router/pin-high"
	if b := PrepareAutoBegin(in); value(b.ExplicitTierPin) != "high" || b.Keyword {
		t.Fatalf("begin facts %+v", b)
	}
	d := chooseTest(t, in)
	assertRoute(t, d, "b", "high", "pinned")
	if d.Clock != 10 || d.Vote != nil || d.Auto.Temporary.Tier != "high" || d.Auto.Requirement != 3 || d.Reason != contract.ReasonPinModel {
		t.Fatalf("pin %+v %+v", d, d.Auto)
	}
	in.RequestedModel = "router/auto"
	in.View.Messages = []protocol.Message{{Role: "user", Parts: []protocol.Part{{Kind: protocol.KindText, Text: "morethink test"}}}}
	if !PrepareAutoBegin(in).Keyword {
		t.Fatal("keyword not recognized for begin")
	}
	d = chooseTest(t, in)
	assertRoute(t, d, "a", "high", "morethink")
	if d.Clock != 10 || d.Auto.Temporary == nil || value(d.Auto.Temporary.KW) != "morethink" || d.Auto.Pending != nil || d.Keyword == nil {
		t.Fatalf("keyword %+v %+v", d, d.Auto)
	}
	in.Turn = turn.Continuation
	in.Point = contract.ReasonTmpRefit
	in.Scope.Auto.Tmp.Value = &contract.AutoTemporary{N: 10, Tier: contract.TierLow, KW: new("morethink"), Pin: &contract.TemporaryPin{M: "a", E: "high", D: "p", P: "p", Own: new(false), Seq: 10}}
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
	if PrepareAutoBegin(in).TemporaryEligible(contract.Pending{M: "a", E: "high", D: "p", P: "p", Own: new(false)}) {
		t.Fatal("held temporary route reusable")
	}
	d = chooseTest(t, in)
	assertRoute(t, d, "b", "high", "morethink")
	if d.Clock != 10 || value(d.Auto.Pending.Tmp) != 10 || d.Auto.Temporary != nil || d.Keyword != nil || d.Reason != contract.ReasonHold {
		t.Fatalf("refit %+v %+v", d, d.Auto)
	}
	in.Auto.Reused = &contract.Pending{M: "b", E: "high", D: "p", P: "p", Own: new(false), Tier: new(contract.TierLow), FB: &contract.PendingFallback{M: "stand", E: "high"}, A: &contract.AutoPending{Tmp: new(uint64(10))}}
	in.Point = contract.ReasonConflictReused
	d, err := ContinueRoute(in)
	if err != nil || value(d.Selected).Model != "b" || value(d.Selected).Tier != contract.TierLow || value(d.Fallback).Model != "stand" || value(d.Auto.Pending.Tmp) != 10 || d.Clock != 10 {
		t.Fatalf("reuse %+v, %v", d, err)
	}
}

func TestAutoDoesNotMutateSnapshot(t *testing.T) {
	in := autoInput(t)
	in.Scope.Vote.L = []contract.VoteEntry{{Tier: "medium", N: 10, K: 2}}
	in.Advice = definite("medium")
	before, err := json.Marshal(in.Scope)
	if err != nil {
		t.Fatal(err)
	}
	_ = chooseTest(t, in)
	after, err := json.Marshal(in.Scope)
	if err != nil || string(before) != string(after) {
		t.Fatalf("scope mutated: %s → %s: %v", before, after, err)
	}
}

// Contract §9 outage differs deliberately from the native Auto selector.
func TestAutoOutageChangeCauseFollowsEffectiveDemand(t *testing.T) {
	for _, equal := range []bool{false, true} {
		in := autoInput(t)
		in.Advice = nil
		in.Point = contract.ReasonNewAsk
		in.Mode = contract.ModeQuality
		in.Scope.Auto.Mode.Value = new(contract.ModeBalanced)
		if !equal {
			in.Scope.Auto.RoutedDemand = new(2.0)
		}
		d := chooseTest(t, in)
		if d.Auto.Pending == nil || d.Auto.Pending.Change == nil || (d.Auto.Pending.Change.CC != nil) != equal || d.Auto.Pending.Accept != nil {
			t.Fatalf("equal demand=%t: proposal=%+v", equal, d.Auto.Pending)
		}
	}
}

func TestAutoClassifierUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		models []string
		held   bool
		model  contract.CatalogName
		reason contract.Reason
	}{
		{"eligible pin", []string{"a", "b"}, false, "a", contract.ReasonClassifierUnavailable},
		{"ineligible pin", []string{"b"}, false, "", contract.ReasonClassifierUnavailable},
		{"held pin", []string{"a", "b"}, true, "b", contract.ReasonHold},
		{"only pin held", []string{"a"}, true, "", contract.ReasonHold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			in.Advice = nil
			in.AllowedModels = tc.models
			if tc.held {
				in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
			}
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.model || d.Reason != tc.reason || d.Clock != 11 || d.Vote != nil {
				t.Fatalf("outage: %+v; route %+v", d, d.Selected)
			}
		})
	}
}

// Contract §7.3: an unknown capability cannot consume pending headroom.
func TestAutoEscalationRequiresDeclaredStrength(t *testing.T) {
	in := autoInput(t)
	in.AllowedModels = []string{"a", "stand"}
	in.Scope.Pin.E = "xhigh"
	in.Scope.Auto.RoutedDemand = new(2.0)
	in.Scope.Auto.Demand = new(uint8(2))
	in.Failure = &turn.Failure{Signature: "ab", Index: 2}
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "xhigh", "escalation-exhausted")
	if d.Escalation == nil || !d.Escalation.Consumed || d.Auto.EscalationSelection != AutoExhausted || value(d.Auto.Pending).Accept != nil {
		t.Fatalf("unknown strength acknowledged escalation: %+v %+v", d, d.Auto)
	}
}

// Contract §10 and AD-69: the directed denylist, strict margin and raw-demand
// streak all matter even when the higher candidate has the cheaper arm.
func TestAutoCrossProviderUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		denied, prior, known bool
		stay, move           float64
		outcome              string
		model                contract.CatalogName
	}{
		{"denied", true, true, true, 8, 1, "upgrade", "b"},
		{"strict margin", false, true, true, 8, 7, "margin-gate", "a"},
		{"insufficient streak", false, false, true, 8, 1, "upgrade-pending", "a"},
		{"both gates clear", false, true, true, 8, 1, "upgrade", "c"},
		{"unknown tax uses max bar", false, true, false, 8, 1, "upgrade-pending", "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(m map[string]any) {
				m["models"].(map[string]any)["a"].(map[string]any)["capability"] = map[string]any{"medium": 1}
			})
			in.AllowedModels = []string{"a", "b", "c"}
			in.Advice = answer("medium", "uncertain", .8, contract.TierProbabilities{Low: .2, Medium: .8})
			if tc.denied {
				in.DeniedPairs = []ProviderPair{{From: "p", To: "q"}}
			}
			if tc.prior {
				in.Scope.Vote.L = []contract.VoteEntry{{Tier: "medium", N: 10, K: 2}}
			}
			in.Cost = func(i CostInput) CostEstimate {
				h := tc.stay
				if i.Move.Alias == "c" {
					h = tc.move
				}
				return CostEstimate{Known: tc.known, Stay: Arm{Known: true, HorizonUSD: tc.stay}, Move: Arm{Known: true, HorizonUSD: h}}
			}
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.model || d.Outcome != tc.outcome {
				t.Fatalf("route=%+v outcome=%s want %s/%s", d.Selected, d.Outcome, tc.model, tc.outcome)
			}
			if !tc.known && (d.Reason != contract.ReasonCostUnknown || d.Estimate.Threshold != .9) {
				t.Fatalf("unknown cost %+v %+v", d, d.Estimate)
			}
		})
	}
}

func TestAutoPinnedHoldRefitsWithoutTick(t *testing.T) {
	in := autoInput(t)
	in.Turn = turn.Continuation
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
	in.Advice = nil
	d, err := ContinueRoute(in)
	if err != nil {
		t.Fatal(err)
	}
	assertRoute(t, d, "b", "low", "model-held")
	if d.Reason != contract.ReasonHold || d.Clock != 10 || d.Auto.Pending != nil || d.Escalation != nil || d.Vote != nil {
		t.Fatalf("pinned hold wrote decision facts: %+v %+v", d, d.Auto)
	}
}

func TestAutoSelectionCostEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		pinned      bool
		reason      contract.Reason
	}{
		{"unpinned without history", "a", false, contract.ReasonNewAsk},
		{"unpinned without price", "stand", false, contract.ReasonCostUnknown},
		{"pinned without history", "a", true, contract.ReasonNewAsk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			in.Cost = GatewayCost
			in.AllowedModels = []string{tc.model}
			if !tc.pinned {
				in.Scope.Pin = nil
			}
			d := chooseTest(t, in)
			if string(value(d.Selected).Model) != tc.model || d.Reason != tc.reason || slices.Contains(d.Secondary, contract.ReasonCostUnknown) {
				t.Fatalf("selection=%+v reason=%s secondary=%v", d.Selected, d.Reason, d.Secondary)
			}
		})
	}
}

func TestAutoDemandRanksBeforeObservedCost(t *testing.T) {
	for _, tc := range []struct {
		name   string
		weaker bool
		effort contract.Effort
	}{
		{"qualifying route", false, "high"},
		{"strongest below demand", true, "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(m map[string]any) {
				m["cache"].(map[string]any)["effortScope"] = "separate"
				if tc.weaker {
					m["models"].(map[string]any)["b"].(map[string]any)["capability"] = map[string]any{"low": 2.5}
				}
			})
			in.Cost = GatewayCost
			model, _ := in.Catalog.Model("a")
			in.Scope.Cache = map[string]contract.CacheObservation{
				CacheIdentity(model, "", contract.EffortMedium, in.Catalog.Cache()): {At: uint64(in.Now.UnixMilli()), Out: 10},
			}
			in.Advice = definite(contract.TierHigh)
			in.Scope.Vote.L = []contract.VoteEntry{{Tier: "high", N: 10, K: 2}}
			d := chooseTest(t, in)
			assertRoute(t, d, "b", tc.effort, "upgrade")
			if d.Estimate == nil || !d.Estimate.Cost.Stay.Known || !d.Estimate.Cost.Move.Estimated || !d.Estimated || value(value(d.Auto.Pending).Accept) != 3 {
				t.Fatalf("estimate=%+v pending=%+v", d.Estimate, d.Auto.Pending)
			}
		})
	}
}

func TestAutoBlockedEscalationKeepsHeadroom(t *testing.T) {
	in := autoInput(t)
	in.AllowedModels = []string{"a", "c"}
	in.Scope.Pin.E = "xhigh"
	in.Scope.Auto.RoutedDemand = new(2.0)
	in.Scope.Auto.Demand = new(uint8(2))
	in.Advice = definite(contract.TierHigh)
	in.Failure = &turn.Failure{Signature: "ab", Index: 2}
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "xhigh", "upgrade-pending")
	if d.Escalation == nil || !d.Escalation.Consumed || d.Auto.EscalationSelection != AutoExhausted || value(d.Auto.Pending).Accept != nil {
		t.Fatalf("escalation=%+v auto=%+v", d.Escalation, d.Auto)
	}
}

func TestAutoOutageUsesPinEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, autoUse string
		held          bool
		model         contract.CatalogName
		reason        contract.Reason
	}{
		{"recovery outside failure hold", "recovery", false, "a", contract.ReasonClassifierUnavailable},
		{"held recovery route", "recovery", true, "b", contract.ReasonHold},
		{"held pin is not cheapest", "", true, "b", contract.ReasonHold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(m map[string]any) {
				if tc.autoUse != "" {
					m["models"].(map[string]any)["a"].(map[string]any)["autoUse"] = map[string]string{"balanced": tc.autoUse}
				}
			})
			in.Advice = nil
			in.Mode = contract.ModeBalanced
			in.Cost = func(i CostInput) CostEstimate {
				var cost float64
				if i.Move.Alias == "a" {
					cost = 1
				}
				return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 1}, Move: Arm{Known: true, HorizonUSD: cost}}
			}
			if tc.held {
				in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
				in.Scope.Auto.Demand = new(uint8(3))
			}
			d := chooseTest(t, in)
			if value(d.Selected).Model != tc.model || d.Reason != tc.reason || tc.held && d.Auto.Requirement != 1 {
				t.Fatalf("route=%+v reason=%s requirement=%g", d.Selected, d.Reason, d.Auto.Requirement)
			}
		})
	}
}

func TestAutoKeywordFloorsDemandBeforeModeShift(t *testing.T) {
	in := autoInput(t)
	in.Mode = contract.ModeQuality
	in.Scope.Pin.E = "low"
	in.Advice.Act = "ops"
	in.Advice.Phase = contract.Nullable[contract.Phase]{Value: &contract.Phase{Choice: "execute", P: 1}}
	in.View.Messages = []protocol.Message{{Role: "user", Parts: []protocol.Part{{Kind: protocol.KindText, Text: "lowthink test"}}}}
	for _, refit := range []bool{false, true} {
		if refit {
			in.Turn, in.Point = turn.Continuation, contract.ReasonTmpRefit
			in.Scope.Auto.Tmp.Value = &contract.AutoTemporary{N: 10, Tier: contract.TierMicro, KW: new("lowthink"), Discount: .5}
		}
		d := chooseTest(t, in)
		assertRoute(t, d, "a", "medium", "lowthink")
		if d.Auto.Requirement != .5 {
			t.Fatalf("refit=%v: requirement=%g", refit, d.Auto.Requirement)
		}
	}
}

func TestAutoLateSavingsUsesDirectionalMass(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    contract.TierProbabilities
		want string
	}{
		{"supported", contract.TierProbabilities{Low: 1}, "cheaper"},
		{"insufficient support", contract.TierProbabilities{Low: .2, Uncertain: .8}, "in-loop-pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(m map[string]any) {
				m["models"].(map[string]any)["b"].(map[string]any)["capability"] = map[string]any{"low": 1}
			})
			in.Turn, in.Point = turn.Continuation, contract.ReasonLateRating
			in.CompletedSince = true
			in.Scope.Rate = &contract.Rate{N: 10, Tier: contract.TierLow, Act: contract.ActivityUncertain, Conf: 1, P: tc.p, T: new(uint64(10)), K: 2}
			if tc.p.Uncertain > tc.p.Low {
				in.Scope.Rate.Tier = contract.TierUncertain
			}
			in.Cost = func(x CostInput) CostEstimate {
				move := 2.0
				if x.Move.Alias == "b" {
					move = 1
				}
				return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 2}, Move: Arm{Known: true, HorizonUSD: move}}
			}
			d := chooseTest(t, in)
			if d.Outcome != tc.want {
				t.Fatalf("outcome=%s estimate=%+v, want %s", d.Outcome, d.Estimate, tc.want)
			}
		})
	}
}

func TestAutoCrossProviderDemandDowngradeRequiresSavings(t *testing.T) {
	in := autoInput(t)
	in.AllowedModels = []string{"a", "c"}
	in.Scope.Auto.Demand, in.Scope.Auto.RoutedDemand = new(uint8(3)), new(3.0)
	in.Scope.Vote.L = []contract.VoteEntry{{Tier: contract.TierMedium, N: 10, K: 2}}
	in.Advice = definite(contract.TierMedium)
	in.Cost = func(x CostInput) CostEstimate {
		move := 1.0
		if x.Move.Alias == "c" {
			move = 2
		}
		return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 1}, Move: Arm{Known: true, HorizonUSD: move}}
	}
	// Make the cross-provider route the only qualifying target.
	in.Mode = contract.ModeQuality
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "margin-gate")
	if d.Auto.Demand != 2 || value(d.Auto.Pending).Accept != nil {
		t.Fatalf("unexpected demand acceptance: %+v", d.Auto)
	}
}

func TestAutoKeywordUsesFreshFailureWithoutConsumingIt(t *testing.T) {
	in := autoInput(t)
	in.Failure = &turn.Failure{Signature: "ab", Index: 2}
	in.View.Messages = []protocol.Message{{Role: "user", Parts: []protocol.Part{{Kind: protocol.KindText, Text: "highthink test"}}}}
	d := chooseTest(t, in)
	assertRoute(t, d, "b", "high", "highthink")
	if value(d.Auto.Temporary).Tier != contract.TierHigh || d.Escalation != nil || d.Vote != nil || d.Auto.Pending != nil || d.Clock != in.Scope.Vote.T {
		t.Fatalf("temporary state=%+v decision=%+v", d.Auto, d)
	}
}

func TestAutoHoldReasonSurvivesUnknownUpgradeTax(t *testing.T) {
	in := autoInput(t, func(m map[string]any) {
		m["models"].(map[string]any)["a"].(map[string]any)["capability"] = map[string]int{"medium": 1, "xhigh": 3}
	})
	in.Advice = definite(contract.TierHigh)
	in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Second)}
	in.Cost = func(x CostInput) CostEstimate { return CostEstimate{Move: Arm{Known: x.Move.Alias == "b"}} }
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "xhigh", "upgrade")
	if d.Reason != contract.ReasonHold || !slices.Contains(d.Secondary, contract.ReasonCostUnknown) {
		t.Fatalf("reason=%s secondary=%v", d.Reason, d.Secondary)
	}
}

func TestAutoRankProposedIncumbentAtStayPrice(t *testing.T) {
	in := autoInput(t, func(m map[string]any) {
		m["cache"] = map[string]string{"mode": "automatic", "effortScope": "shared"}
		m["policy"] = map[string]int{"downgradeHorizonTurns": 1}
		models := m["models"].(map[string]any)
		a, b := models["a"].(map[string]any), models["b"].(map[string]any)
		a["input"], a["cacheRead"], b["input"] = 10, 1, 4
	})
	in.Cost, in.InputTokens = GatewayCost, new(100)
	in.Scope.Pin.Proposal = &contract.Proposal{N: 1, CE: 1}
	in.Scope.Auto.Demand, in.Scope.Auto.RoutedDemand = new(uint8(3)), new(3.0)
	in.Scope.Vote.L = []contract.VoteEntry{{Tier: contract.TierLow, N: 10, K: 2}}
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "same-route")
	if !d.Estimate.Cost.Stay.Estimated || d.Estimate.Cost.Stay.HorizonUSD >= .0004 {
		t.Fatalf("expected a cheaper steady stay: %+v", d.Estimate.Cost)
	}
}

func TestAutoTemporaryRefitDoesNotBorrowProposalPrice(t *testing.T) {
	in := autoInput(t, func(m map[string]any) { delete(m, "cache") })
	in.Cost, in.Point, in.RequestedModel = GatewayCost, contract.ReasonTmpRefit, "router/pin-high"
	in.Scope.Pin.Proposal = &contract.Proposal{N: 1, CE: 1}
	in.Scope.Auto.Tmp.Value = &contract.AutoTemporary{N: 10, Tier: contract.TierHigh,
		Pin: &contract.TemporaryPin{M: "b", E: "high", D: "p", P: "p", Seq: 10}}
	d := chooseTest(t, in)
	if stay := d.Estimate.Cost.Stay; stay.Estimated || stay.Known {
		t.Fatalf("temporary pin got parked proposal estimate: %+v", stay)
	}
}

func TestAutoProposedStayCost(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		observed   bool
		first      float64
	}{
		{"steady read", "explicit", false, .00005},
		{"steady input", "", false, .0001},
		{"observed cold", "explicit", true, .0002},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(m map[string]any) {
				cache := map[string]string{"effortScope": "shared"}
				if tc.mode != "" {
					cache["mode"] = tc.mode
				}
				m["cache"] = cache
			})
			in.Cost, in.InputTokens = GatewayCost, new(100)
			in.Scope.Pin.Proposal = &contract.Proposal{N: 1, CE: 1}
			if tc.observed {
				m, _ := in.Catalog.Model("a")
				in.Scope.Cache = map[string]contract.CacheObservation{CacheIdentity(m, "", "medium", in.Catalog.Cache()): {At: 1, In: 100}}
			}
			d := chooseTest(t, in)
			stay := d.Estimate.Cost.Stay
			if !stay.Known || stay.Warm || stay.Estimated == tc.observed || math.Abs(stay.FirstUSD-tc.first) > 1e-12 || !tc.observed && stay.FirstUSD != stay.SteadyUSD {
				t.Fatalf("stay=%+v", stay)
			}
		})
	}
}

func TestUnpinnedAutoPricesUnsetCacheMode(t *testing.T) {
	in := autoInput(t, func(m map[string]any) { m["cache"] = map[string]string{"effortScope": "shared"} })
	in.Scope.Pin = nil
	in.Cost = GatewayCost
	in.AllowedModels = []string{"a"}
	in.Auto.DefaultEffort = "medium"
	model, _ := in.Catalog.Model("a")
	in.Scope.Cache = map[string]contract.CacheObservation{CacheIdentity(model, "", "medium", in.Catalog.Cache()): {At: uint64(in.Now.UnixMilli()), Reads: 100, Out: 1}}
	in.Scope.Output = map[string]contract.OutputObservation{OutputIdentity(model, "medium"): {At: uint64(in.Now.UnixMilli()), Out: 10}}
	in.View.MaxTokens = 100
	d := chooseTest(t, in)
	if d.Reason != contract.ReasonNewAsk || value(d.Selected).Alias != "a" || d.Estimated || d.Estimate == nil || !d.Estimate.Cost.Move.Known || d.Estimate.Cost.Move.Warm || math.Abs(d.Estimate.Cost.Move.FirstUSD-.00002) > 1e-12 {
		t.Fatalf("expected observed output with input prices: %+v", d)
	}
}

func TestAutoTemporaryRefitPreservesTurnContext(t *testing.T) {
	for _, tc := range []struct {
		name  string
		point turn.Point
		model contract.CatalogName
	}{
		{"retry rejected opening ask", turn.NewAsk, "b"},
		{"continuation uses temporary serving domain", turn.Continuation, "c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			in.Turn, in.Point = tc.point, contract.ReasonTmpRefit
			in.RequestedModel = "router/pin-high"
			in.Scope.Auto.Tmp.Value = &contract.AutoTemporary{N: 10, Tier: contract.TierHigh}
			if tc.point == turn.NewAsk {
				in.Scope.Pin = nil
			} else {
				in.AllowedModels = []string{"a", "b", "c"}
				in.Scope.Auto.Tmp.Value.Pin = &contract.TemporaryPin{M: "c", E: "high", D: "q", P: "q", Own: new(false), Seq: 10}
				in.Cost = func(x CostInput) CostEstimate {
					move := 1.0
					if x.Move.Alias == "c" {
						move = 2
					}
					return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 2}, Move: Arm{Known: true, HorizonUSD: move}}
				}
			}
			d := chooseTest(t, in)
			assertRoute(t, d, tc.model, "high", "pinned")
			if d.Reason != contract.ReasonTmpRefit || value(value(d.Auto.Pending).Tmp) != 10 || d.Clock != in.Scope.Vote.T {
				t.Fatalf("refit changed override state: %+v %+v", d, d.Auto)
			}
		})
	}
}

func TestAutoInvalidPinRetainsProvider(t *testing.T) {
	for _, tc := range []struct {
		name, effort, domain string
		advice               contract.Tier
		want                 contract.Effort
	}{
		{"removed effort", "none", "p", contract.TierHigh, "xhigh"},
		{"changed domain", "medium", "old-domain", contract.TierLow, "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t, func(m map[string]any) { m["aliasDefaults"] = map[string]string{"router/auto": "c"} })
			in.Scope.Pin.E, in.Scope.Pin.D = contract.StateEffort(tc.effort), tc.domain
			in.AllowedModels = []string{"a", "c"}
			in.DeniedPairs = []ProviderPair{{From: "p", To: "q"}}
			in.Advice = definite(tc.advice)
			d := chooseTest(t, in)
			assertRoute(t, d, "a", tc.want, "forced")
			in.Advice = nil
			d = chooseTest(t, in)
			if d.Selected != nil || d.Reason != contract.ReasonClassifierUnavailable {
				t.Fatalf("outage picked an invalid pin: %+v", d)
			}
		})
	}
}

func TestAutoForcedCrossProviderRefitDoesNotCompareAgainstHeldPin(t *testing.T) {
	for _, tc := range []struct {
		name     string
		discount bool
	}{
		{"upgrade evidence not required", false},
		{"downgrade savings not required", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := autoInput(t)
			in.AllowedModels = []string{"a", "c"}
			in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
			in.Cost = func(CostInput) CostEstimate {
				return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 1}, Move: Arm{Known: true, HorizonUSD: 2}}
			}
			if tc.discount {
				in.Advice.Act = "ops"
				in.Advice.Phase = contract.Nullable[contract.Phase]{Value: &contract.Phase{Choice: "execute", P: 1}}
			}
			assertRoute(t, chooseTest(t, in), "c", "high", "forced")
		})
	}
}

func TestAutoHorizonCostTieKeepsIncumbent(t *testing.T) {
	in := autoInput(t, func(m map[string]any) {
		m["cache"] = map[string]string{"mode": "automatic", "effortScope": "shared"}
		m["policy"] = map[string]int{"downgradeHorizonTurns": 4}
		models := m["models"].(map[string]any)
		for _, tc := range []struct {
			alias, effort string
			input, read   float64
		}{{"a", "medium", .10, .01}, {"b", "low", .07, .02}} {
			model := models[tc.alias].(map[string]any)
			model["input"], model["cacheRead"], model["contextWindow"] = tc.input, tc.read, 10000
			model["capability"] = map[string]int{tc.effort: 3}
		}
	})
	in.RequestedModel, in.InputTokens, in.Cost = "router/pin-high", new(1000), GatewayCost
	in.Scope.Cache = map[string]contract.CacheObservation{"p/a//": {}, "p/b//": {}}
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "medium", "pinned")
}

func TestAutoHeldStrongerRouteReportsHoldOnExhaustion(t *testing.T) {
	in := autoInput(t)
	in.Scope.Pin.E = "xhigh"
	in.Scope.Auto.Demand, in.Scope.Auto.RoutedDemand = new(uint8(2)), new(2.0)
	in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Second)}
	in.Failure = &turn.Failure{Signature: "ab", Index: 2}
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "xhigh", "escalation-exhausted")
	if d.Reason != contract.ReasonHold || d.Escalation == nil || !d.Escalation.Consumed || d.Auto.EscalationSelection != AutoExhausted {
		t.Fatalf("escalation=%+v auto=%+v reason=%s", d.Escalation, d.Auto, d.Reason)
	}
}

func TestAutoReplayPreservesPassthrough(t *testing.T) {
	for _, reason := range []contract.Reason{contract.ReasonPinned, contract.ReasonConflictReused} {
		for _, tc := range []struct {
			name   string
			effort contract.Effort
			pt     bool
		}{
			{name: "missing effort", effort: contract.EffortNone, pt: true},
			{name: "requested effort", effort: contract.EffortMedium, pt: true},
			{name: "explicit default-model stand-in", effort: contract.EffortMedium},
		} {
			t.Run(string(reason)+"/"+tc.name, func(t *testing.T) {
				in := autoInput(t)
				in.Advice = nil
				pin := &contract.Pin{M: "a", E: "none", D: "p", P: "p", Own: new(false), Seq: 1}
				if !tc.pt {
					pin.M = "b"
				}
				if tc.effort != contract.EffortNone {
					in.View.OutputConfig = json.RawMessage(`{"effort":"medium"}`)
				}
				lin := contract.Lineage{C: 3, H: "same"}
				p := contract.Pending{M: "a", E: contract.StateEffort(tc.effort), D: "p", P: "p", Own: new(false), PT: tc.pt, Seq: 2, C: lin.C,
					Exp: uint64(in.Now.Add(time.Minute).UnixMilli()), A: &contract.AutoPending{Accept: new(2.0)}}
				in.Scope.Pin, in.Scope.Lin = pin, &lin
				in.Scope.Pend = map[string]contract.Pending{"winner": p}
				_, res := state.Begin(&in.Scope, state.BeginInput{Engine: contract.RolloutAuto, AttemptID: "retry", Lineage: lin,
					ConflictRetry: reason == contract.ReasonConflictReused, PendingTTL: time.Minute}, in.Now)
				in.Scope, in.Point, in.Auto.Reused = res.Record, res.Reason, res.Pending
				d, err := ContinueRoute(in)
				if err != nil || d.Reason != reason || (d.Selected == nil) != tc.pt || d.Fallback != nil || value(value(d.Auto.Pending).Accept) != 2 {
					t.Fatalf("replay=%+v pending=%+v err=%v", d, res.Pending, err)
				}
				if !tc.pt && (d.Selected.Model != "a" || d.Selected.Effort != tc.effort) {
					t.Fatalf("explicit selection changed: %+v", d.Selected)
				}
			})
		}
	}
}

func TestAutoReplayPassthroughWithDifferentSettledPin(t *testing.T) {
	in := autoInput(t)
	in.Scope.Pin = &contract.Pin{M: "b", E: "high", D: "p", P: "p", Own: new(false), Tier: new(contract.TierHigh)}
	in.AllowedModels = []string{"a"}
	in.Advice = nil
	if d := chooseTest(t, in); d.Selected != nil || d.Reason != contract.ReasonClassifierUnavailable {
		t.Fatalf("opening decision: %+v", d)
	}
	in.Point = contract.ReasonPinned
	in.Auto.Reused = &contract.Pending{M: "a", E: "none", D: "p", P: "p", Own: new(false), PT: true}
	d, err := ContinueRoute(in)
	if err != nil || d.Selected != nil || d.Fallback != nil || d.Reason != contract.ReasonPinned {
		t.Fatalf("exact replay: %+v: %v", d, err)
	}
}

func TestAutoHeldDefaultInitializesRoutedDemand(t *testing.T) {
	in := autoInput(t)
	in.RequestedModel = "router/pin-high"
	in.Auto.DefaultEffort = contract.EffortHigh
	in.Scope.Pin, in.Scope.Vote, in.Scope.Auto = nil, nil, nil
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
	d := chooseTest(t, in)
	assertRoute(t, d, "b", "high", "pinned")
	rec, res := state.Commit(state.Record{Ver: new(uint64(1))}, state.CommitInput{Ver: 1, AttemptID: "attempt", Point: contract.ReasonNewAsk, Pending: contract.Pending{M: "b", E: "high", D: "p", P: "p", Own: new(false)}, Auto: &state.AutoCommitInput{BaselineDemand: d.Auto.BaselineDemand, IncumbentCapability: d.Auto.IncumbentCapability, Temporary: d.Auto.Temporary}}, in.Now)
	if res.Conflict || value(value(rec.Auto).RoutedDemand) != 1.5 {
		t.Fatalf("initialized Auto=%+v routedDemand=%g", rec.Auto, value(value(rec.Auto).RoutedDemand))
	}
}

func TestAutoHoldForcesRefitToAlreadyPreferredTarget(t *testing.T) {
	in := autoInput(t)
	in.Cost = func(i CostInput) CostEstimate {
		cost := 1.
		if i.Move.Model == "b" {
			cost = .5
		}
		return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 1}, Move: Arm{Known: true, HorizonUSD: cost}}
	}
	assertRoute(t, chooseTest(t, in), "a", "medium", "no-evidence")
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
	d := chooseTest(t, in)
	assertRoute(t, d, "b", "low", "forced")
	if d.Reason != contract.ReasonHold {
		t.Fatalf("reason=%s, want hold", d.Reason)
	}
}

func TestAutoKeywordReportsCostForServedEffort(t *testing.T) {
	in := autoInput(t, func(m map[string]any) { m["cache"] = map[string]string{"mode": "disabled", "effortScope": "separate"} })
	in.AllowedModels = []string{"a"}
	in.Cost = GatewayCost
	in.InputTokens = new(100)
	m, _ := in.Catalog.Model("a")
	in.Scope.Cache = map[string]contract.CacheObservation{CacheIdentity(m, "", contract.EffortMedium, in.Catalog.Cache()): {At: uint64(in.Now.UnixMilli()), Out: 10}}
	in.View.Messages = []protocol.Message{{Role: "user", Parts: []protocol.Part{{Kind: protocol.KindText, Text: "morethink test"}}}}
	d := chooseTest(t, in)
	assertRoute(t, d, "a", "high", "morethink")
	if d.Reason != contract.ReasonKeyword || !d.Estimated || slices.Contains(d.Secondary, contract.ReasonCostUnknown) {
		t.Fatalf("expected estimated cost for the selected effort: %+v", d)
	}
}

func TestAutoHoldChangesEscalationDestination(t *testing.T) {
	in := autoInput(t, func(m map[string]any) {
		models := m["models"].(map[string]any)
		models["c"].(map[string]any)["provider"] = "p"
		models["b"].(map[string]any)["capability"] = map[string]int{"low": 2, "high": 2}
	})
	in.AllowedModels = []string{"a", "b", "c"}
	in.Scope.Pin.E = "xhigh"
	in.Scope.Auto.RoutedDemand = new(2.0)
	in.Failure = &turn.Failure{Signature: "ab", Index: 2}
	in.Cost = func(i CostInput) CostEstimate {
		cost := 1.
		if i.Move.Model == "b" {
			cost = .5
		}
		return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 1}, Move: Arm{Known: true, HorizonUSD: cost}}
	}
	assertRoute(t, chooseTest(t, in), "c", "high", "escalation")
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
	d := chooseTest(t, in)
	assertRoute(t, d, "b", "low", "forced")
	if d.Reason != contract.ReasonHold || d.Escalation == nil || !d.Escalation.Consumed {
		t.Fatalf("reason=%s escalation=%+v", d.Reason, d.Escalation)
	}
	in.HeldModels["b"] = in.Now.Add(time.Second)
	d = chooseTest(t, in)
	assertRoute(t, d, "c", "high", "forced")
	if d.Reason != contract.ReasonEscalation || d.Escalation == nil || !d.Escalation.Consumed {
		t.Fatalf("reason=%s escalation=%+v", d.Reason, d.Escalation)
	}
}

func TestAutoHeldIncumbentCashGateFallsToPassthrough(t *testing.T) {
	in := autoInput(t, func(m map[string]any) {
		m["aliasDefaults"] = map[string]string{"router/auto": "c"}
	})
	in.Cost = func(i CostInput) CostEstimate {
		move := Arm{Known: true, ColdWriteKnown: true, HorizonUSD: 10}
		if i.Move.Model == "b" {
			move.ColdWriteUSD, move.HorizonUSD = 2.1, 1
		}
		return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: 10}, Move: move}
	}
	assertRoute(t, chooseTest(t, in), "a", "medium", "cash-gate")
	in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Second)}
	d := chooseTest(t, in)
	if d.Selected != nil || d.Fallback != nil || d.Outcome != "no-route" || d.Reason != contract.ReasonHold {
		t.Fatalf("held cash-gate decision: %+v", d)
	}
}

func TestAutoRetryRechecksRecordedRoute(t *testing.T) {
	for _, point := range []contract.Reason{contract.ReasonPinned, contract.ReasonConflictReused} {
		t.Run(string(point), func(t *testing.T) {
			for _, held := range []bool{false, true} {
				in := autoInput(t)
				in.Turn, in.Point = turn.NewAsk, point
				in.Auto.Reused = &contract.Pending{M: "a", E: "low", D: "p", P: "p", Own: new(false), Tier: new(contract.TierLow)}
				in.Scope.Run = &contract.DomainRun{M: "a", E: "low", D: "p", P: "p", Own: new(false)}
				in.AllowedModels = []string{"c"}
				if held {
					in.AllowedModels = append(in.AllowedModels, "a")
					in.HeldModels = map[string]time.Time{"a": in.Now.Add(time.Minute)}
				}
				d, err := ContinueRoute(in)
				if err != nil || value(d.Selected).Model != "c" || (d.Reason == contract.ReasonHold) != held || d.Clock != 10 || d.Vote != nil {
					t.Fatalf("held=%t: new-ask retry did not recheck under new-ask compatibility: %+v, %v", held, d, err)
				}
				in.Turn = turn.Continuation
				d, err = ContinueRoute(in)
				if err != nil || d.Selected != nil {
					t.Fatalf("held=%t: retry escaped the open loop: %+v, %v", held, d, err)
				}
			}
		})
	}
}

func TestAutoRetryRechecksRecordedFallback(t *testing.T) {
	in := autoInput(t)
	in.Point = contract.ReasonPinned
	in.Auto.Reused = &contract.Pending{M: "a", E: "medium", D: "p", P: "p", Own: new(false), Tier: new(contract.TierLow), FB: &contract.PendingFallback{M: "stand", E: "medium", Tier: new(contract.TierMicro)}}
	in.AllowedModels = append(in.AllowedModels, "stand")
	d, err := ContinueRoute(in)
	if err != nil || value(d.Selected).Model != "a" || value(d.Fallback).Model != "stand" || value(d.Fallback).Tier != contract.TierMicro {
		t.Fatalf("eligible fallback lost recorded pair or tier: %+v, %v", d, err)
	}
	in.HeldAccounts = map[string]time.Time{"account": in.Now.Add(time.Minute)}
	d, err = ContinueRoute(in)
	if err != nil || value(d.Selected).Model != "a" || d.Fallback != nil {
		t.Fatalf("held fallback was replayed: %+v, %v", d, err)
	}
}

func TestAutoRetryDeniedPairAndEmptyGate(t *testing.T) {
	for _, keepIncumbent := range []bool{true, false} {
		in := autoInput(t)
		in.Turn, in.Point = turn.NewAsk, contract.ReasonPinned
		in.Scope.Pin = &contract.Pin{M: "a", E: "low", D: "p", P: "p", Own: new(false)}
		in.Auto.Reused = &contract.Pending{M: "c", E: "high", D: "q", P: "q", Own: new(false)}
		in.AllowedModels = []string{"c"}
		if keepIncumbent {
			in.AllowedModels = append(in.AllowedModels, "a")
		}
		d, err := ContinueRoute(in)
		if err != nil || value(d.Selected).Model != "c" {
			t.Fatalf("pair rejected before denial: %+v, %v", d, err)
		}
		in.DeniedPairs = []ProviderPair{{From: "p", To: "q"}}
		d, err = ContinueRoute(in)
		if err != nil || d.Clock != 10 || d.Vote != nil ||
			keepIncumbent && value(d.Selected).Model != "a" ||
			!keepIncumbent && (d.Selected != nil || d.Reason != contract.ReasonGateRejected) {
			t.Fatalf("keep incumbent=%t: retry bypassed denied pair or lost gate reason: %+v, %v", keepIncumbent, d, err)
		}
	}
}

func TestAutoRetryWithNoAllowedCandidate(t *testing.T) {
	in := autoInput(t)
	in.Turn, in.Point = turn.NewAsk, contract.ReasonPinned
	in.Auto.Reused = &contract.Pending{M: "a", E: "medium", D: "p", P: "p", Own: new(false)}
	in.AllowedModels = nil
	d, err := ContinueRoute(in)
	if err != nil || d.Selected != nil || d.Reason != contract.ReasonGateRejected || d.Clock != 10 || d.Vote != nil {
		t.Fatalf("empty retry gate: %+v, %v", d, err)
	}
}

func TestAutoRetryCashCapDoesNotBlockStay(t *testing.T) {
	for _, allowMove := range []bool{false, true} {
		in := autoInput(t)
		in.Turn, in.Point = turn.NewAsk, contract.ReasonPinned
		in.Scope.Pin = &contract.Pin{M: "a", E: "medium", D: "p", P: "p", Own: new(false), Tier: new(contract.TierLow)}
		in.Auto.Reused = &contract.Pending{M: "b", E: "high", D: "p", P: "p", Own: new(false)}
		in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Minute)}
		in.AllowedModels = []string{"a", "b"}
		// All of a's efforts exceed the cap. With the alternative excluded,
		// order the eligible incumbent first. Otherwise a different pair wins.
		in.Cost = func(cost CostInput) CostEstimate {
			price := 3.0
			if allowMove && cost.Move.Effort == "high" {
				price = 2.5
			}
			return CostEstimate{Known: true, Move: Arm{Known: true, HorizonUSD: price, ColdWriteKnown: true, ColdWriteUSD: price}}
		}
		d, err := ContinueRoute(in)
		if err != nil || value(d.Selected).Model != "a" || value(d.Selected).Effort != "medium" || d.Reason != contract.ReasonHold || d.Clock != 10 || d.Vote != nil || allowMove && d.Outcome != "cash-gate" {
			t.Fatalf("move=%t: cold cost blocked the eligible incumbent: %+v, %v", allowMove, d, err)
		}
	}
}

func TestAutoCashCappedRetryReportsOnlyCausalHold(t *testing.T) {
	for _, heldCanServe := range []bool{false, true} {
		in := autoInput(t)
		in.Point = contract.ReasonPinned
		in.AllowedModels = []string{"b", "c"}
		in.Auto.Reused = &contract.Pending{M: "a", E: "medium", D: "p", P: "p", Own: new(false)}
		in.HeldModels = map[string]time.Time{"c": in.Now.Add(time.Minute)}
		in.Cost = func(cost CostInput) CostEstimate {
			price := 3.0
			if cost.Move.Model == "c" && heldCanServe {
				price = 1.0
			}
			return CostEstimate{Known: true, Move: Arm{Known: true, HorizonUSD: price, ColdWriteKnown: true, ColdWriteUSD: price}}
		}
		want := contract.ReasonGateRejected
		if heldCanServe {
			want = contract.ReasonHold
		}
		d, err := ContinueRoute(in)
		if err != nil || d.Selected != nil || d.Reason != want || d.Clock != 10 || d.Vote != nil {
			t.Errorf("held route can serve=%t: %+v, %v; want %s", heldCanServe, d, err, want)
		}
	}
}

func TestAutoCashCappedRetryPreservesHeldRecordedGate(t *testing.T) {
	in := autoInput(t)
	in.Point = contract.ReasonPinned
	in.AllowedModels = []string{"b", "c"}
	in.Auto.Reused = &contract.Pending{M: "b", E: "high", D: "p", P: "p", Own: new(false)}
	in.HeldModels = map[string]time.Time{"b": in.Now.Add(time.Minute)}
	in.Cost = func(CostInput) CostEstimate {
		return CostEstimate{Known: true, Move: Arm{Known: true, HorizonUSD: 3, ColdWriteKnown: true, ColdWriteUSD: 3}}
	}
	d, err := ContinueRoute(in)
	if err != nil || d.Selected != nil || d.Reason != contract.ReasonHold {
		t.Fatalf("retry lost the held recorded route's gate: %+v, %v", d, err)
	}
}
