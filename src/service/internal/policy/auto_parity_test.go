package policy

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

type autoParityResult struct {
	Alias, Model  contract.CatalogName
	Effort        contract.Effort
	Outcome       string
	Reason        contract.Reason
	Demand        uint8
	DemandOutcome string
	Requirement   float64
	Accept        *float64
}

type autoEligibilityExclusion struct {
	Route    nativePair
	Why, Ref string
}

type autoParityCall struct {
	Fn                    string
	Catalog               json.RawMessage
	Input                 Input
	Expected              *autoParityResult
	CostInputs            map[string]CostEstimate
	LegacyInput, Golden   json.RawMessage
	EligibilityExclusions []autoEligibilityExclusion
}

type autoParityCase struct {
	Name, Source string
	Line         int
	Calls        []autoParityCall
}

type autoDivergence struct {
	Name, Ref                string
	Call                     int
	Old, New                 autoParityResult
	OldEstimate, NewEstimate *Estimate
}

func autoResult(d Decision) autoParityResult {
	s := value(d.Selected)
	a := value(d.Auto)
	return autoParityResult{s.Alias, s.Model, s.Effort, d.Outcome, d.Reason, a.Demand, a.DemandOutcome, a.Requirement, value(a.Pending).Accept}
}

func TestAutoParityCacheEvidence(t *testing.T) {
	raw, err := os.ReadFile("testdata/parity/auto.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct{ Vectors []autoParityCase }
	decodeParity(t, raw, &data)
	for _, vector := range data.Vectors {
		if vector.Name != "each tier pin is exact demand without quality margin and restores the normal route/state/switch" {
			continue
		}
		for _, c := range vector.Calls {
			if c.Expected == nil {
				continue
			}
			var old struct {
				Facts struct{ LastRequest struct{ Model string } }
			}
			decodeParity(t, c.LegacyInput, &old)
			if old.Facts.LastRequest.Model != "claude-opus-5-5" {
				continue
			}
			obs, ok := c.Input.Scope.Cache["mock/claude-opus-5-5//xhigh"]
			if !ok || obs.Out != 10 || obs.Reads != 800 || len(c.Input.Scope.Cache) != 1 {
				t.Fatalf("expected only the measured Opus reply, got %v", c.Input.Scope.Cache)
			}
			return
		}
	}
	t.Fatal("no complete route projection for the tier-pin case")
}

func TestAutoParitySeparateEffortObservations(t *testing.T) {
	var data struct{ Vectors []autoParityCase }
	readParity(t, "auto.json", &data)
	tested := 0
	for _, v := range data.Vectors {
		for _, c := range v.Calls {
			if c.Expected == nil {
				continue
			}
			var old struct {
				Config struct{ Cache struct{ EffortScope string } }
				Facts  struct {
					LastRequest struct {
						Model        string
						Effort       contract.Effort
						OutputTokens uint64
					}
				}
			}
			decodeParity(t, c.LegacyInput, &old)
			reply := old.Facts.LastRequest
			if old.Config.Cache.EffortScope != "separate" || reply.Model != "deepseek-flash[1m]" || reply.Effort != "low" {
				continue
			}
			tested++
			cfg, err := catalog.Parse(c.Catalog)
			if err != nil {
				t.Fatal(err)
			}
			m, ok := cfg.Model("flash")
			if !ok || cfg.Cache().EffortScope != "separate" {
				t.Fatalf("catalog changed separate cache scope: %+v", cfg.Cache())
			}
			in := CostInput{Catalog: cfg, Tokens: 1000, Now: c.Input.Now, Observations: c.Input.Scope.Cache,
				Stay: Selection{Alias: "flash", Effort: "low"}, Move: Selection{Alias: "flash", Effort: "high"}}
			obs, ok := in.Observations[CacheIdentity(m, "", "low", cfg.Cache())]
			if !ok || obs.Out != reply.OutputTokens {
				t.Errorf("missing measured low-effort output: %v", in.Observations)
			}
			if cost := GatewayCost(in); !cost.Stay.Known || !cost.Move.Known || !cost.Move.Estimated || cost.Move.Warm {
				t.Errorf("missing separate-effort cold estimate: %+v", cost)
			}
		}
	}
	if tested == 0 {
		t.Fatal("no measured separate-effort projections")
	}
}

func testAutoParity(t *testing.T) {
	var data struct {
		Revision   string
		Files      map[string]struct{ Total, Vectors, Exclusions int }
		Vectors    []autoParityCase
		Exclusions []struct {
			Name, Source, Why, Ref string
			Line                   int
		}
	}
	readParity(t, "auto.json", &data)
	counts := map[string][2]int{}
	seen := map[string]bool{}
	account := func(src, name string, line, n int) {
		key := src + ":" + name
		if src == "" || name == "" || line < 1 || seen[key] {
			t.Fatalf("invalid or duplicate Auto case %q:%d %q", src, line, name)
		}
		seen[key] = true
		count := counts[src]
		count[n]++
		counts[src] = count
	}
	for _, e := range data.Exclusions {
		account(e.Source, e.Name, e.Line, 1)
		if e.Ref == "" || e.Why == "" {
			t.Fatalf("missing exclusion rationale: %+v", e)
		}
	}
	divs := []autoDivergence{}
	type policyDivergence struct {
		Name            string
		Call            int
		Field           string
		Native, Gateway any
	}
	// D57 changes capability fallback even under the same injected native cost.
	// Record the exact changed results without editing the exported old-router vectors.
	changes := []policyDivergence{}
	for _, v := range data.Vectors {
		account(v.Source, v.Name, v.Line, 0)
		t.Run(v.Name, func(t *testing.T) {
			checked := 0
			keys := map[string]string{}
			for j, c := range v.Calls {
				if c.Expected == nil {
					if !checkAutoStage(t, c, keys) {
						t.Errorf("unsupported Auto stage %q at call %d", c.Fn, j)
					} else {
						checked++
					}
					continue
				}
				checked++
				in := c.Input
				var err error
				in.Catalog, err = catalog.Parse(c.Catalog)
				if err != nil {
					t.Errorf("call %d catalog: %v", j, err)
					continue
				}
				migrateParityOutputs(&in)
				in.Cost = func(x CostInput) CostEstimate {
					key, _ := json.Marshal([2]string{string(x.Move.Alias), string(x.Move.Effort)})
					cost, ok := c.CostInputs[string(key)]
					if !ok {
						t.Errorf("call %d missing native cost for %s", j, key)
					}
					return cost
				}
				run := ChooseRoute
				if c.Fn == "continueRoute" {
					run = ContinueRoute
				}
				old, err := run(in)
				if err != nil {
					t.Fatal(err)
				}
				got := autoResult(old)
				differed := !reflect.DeepEqual(got, *c.Expected)
				if differed {
					changes = append(changes, policyDivergence{v.Name, j, "decision", c.Expected, got})
				}
				var reference struct {
					Move struct {
						Evidence *nativeMoveEvidence
						State    struct{ RoutedDemand float64 }
					}
				}
				var nativeInput struct{ Pin, State json.RawMessage }
				decodeParity(t, c.Golden, &reference)
				decodeParity(t, c.LegacyInput, &nativeInput)
				// An initializing native pin leaves routed demand at its initial value.
				if presentJSON(nativeInput.Pin) && !presentJSON(nativeInput.State) {
					a := value(old.Auto)
					initial := float64(a.BaselineDemand)
					if a.IncumbentCapability != nil {
						initial = *a.IncumbentCapability
					}
					if initial != reference.Move.State.RoutedDemand {
						changes = append(changes, policyDivergence{v.Name, j, "initialized routed demand", reference.Move.State.RoutedDemand, initial})
					}
				}
				if !differed {
					checkAutoMoveEvidence(t, old.Estimate, reference.Move.Evidence)
				}
				in.Cost = nil
				gateway, err := run(in)
				if err != nil {
					t.Fatal(err)
				}
				if next := autoResult(gateway); !reflect.DeepEqual(got, next) {
					divs = append(divs, autoDivergence{v.Name, "contract.md §10 Cross-provider moves", j, got, next, old.Estimate, gateway.Estimate})
				}
			}
			if checked == 0 {
				t.Error("no comparable Auto policy assertion")
			}
		})
	}
	for _, src := range []string{"test/auto-engine.test.mjs", "test/auto-startup.test.mjs", "test/auto-activity.test.mjs", "test/hook-auto.test.mjs"} {
		want, ok := data.Files[src]
		n := counts[src]
		if !ok || want.Total < 1 || n[0] != want.Vectors || n[1] != want.Exclusions || n[0]+n[1] != want.Total {
			t.Errorf("%s accounted %v, manifest %+v", src, n, want)
			continue
		}
		t.Logf("%s: %d/%d vectors (%.1f%%), %d excluded", src, n[0], want.Total, float64(n[0])*100/float64(want.Total), n[1])
	}
	if t.Failed() {
		return
	}
	verifyDivergences(t, "auto-policy-divergence.json", changes)
	verifyDivergences(t, "auto-cost-model-divergence.json", divs)
}

func parityJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func readParity(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "parity", name)) // #nosec G304 -- The test harness supplies this fixture path.
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func verifyDivergences(t *testing.T, name string, v any) {
	t.Helper()
	path := filepath.Join("testdata", "parity", name)
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if os.Getenv("UPDATE_POLICY_COST_DIVERGENCE") == "1" {
		if err := os.WriteFile(path, b, 0644); err != nil { // #nosec G306 -- Generated parity vectors are public test fixtures.
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path) // #nosec G304 -- The test harness supplies this fixture path.
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(b) {
		t.Fatalf("%s differs; inspect and regenerate with UPDATE_POLICY_COST_DIVERGENCE=1", path)
	}
}

type nativePair struct {
	Model  contract.CatalogName
	Effort *contract.Effort
}

func (r nativePair) selection() Selection {
	return Selection{Alias: r.Model, Model: r.Model, Effort: value(r.Effort)}
}

type nativeCandidate struct {
	Route                           nativePair
	Capability                      *float64
	Eligible, Incumbent, Selectable bool
	Estimate                        *struct{ MaxUSD float64 }
}

func (c nativeCandidate) candidate() autoCandidate {
	gate := contract.ReasonGateRejected
	if c.Eligible && (c.Selectable || c.Incumbent) {
		gate = ""
	}
	return autoCandidate{route: c.Route.selection(), capability: c.Capability, incumbent: c.Incumbent, gate: gate,
		cost: CostEstimate{Move: Arm{Known: c.Estimate != nil, HorizonUSD: value(c.Estimate).MaxUSD}}}
}

func checkAutoTarget(t *testing.T, c autoParityCall) {
	t.Helper()
	var args struct {
		Candidates           []nativeCandidate
		Demand               float64
		Mode                 contract.Mode
		Escalation, Headroom bool
	}
	var want struct {
		Route       *nativePair
		Capability  *float64
		Requirement float64
		Reason      string
	}
	decodeParity(t, c.LegacyInput, &args)
	decodeParity(t, c.Golden, &want)
	level := requirement(args.Demand, args.Mode)
	candidates := make([]autoCandidate, 0, len(args.Candidates))
	var incumbent *nativeCandidate
	for _, candidate := range args.Candidates {
		candidates = append(candidates, candidate.candidate())
		if candidate.Incumbent && candidate.Eligible {
			incumbent = &candidate
		}
	}
	seeking := incumbent != nil && (args.Escalation || args.Headroom)
	got := targetOf(candidates, level, seeking, false, false, value(incumbent).Capability)
	if got == nil && seeking {
		current := incumbent.candidate()
		got = &current
	}
	if level != want.Requirement || (got == nil) != (want.Route == nil) || got != nil && (got.route != want.Route.selection() || !reflect.DeepEqual(got.capability, want.Capability)) {
		t.Errorf("target %v at %g, want %s", got, level, c.Golden)
	}
}

type nativeDemandState struct {
	Demand             uint8
	Turn               uint64
	Votes              []int
	HoldUntilTurn      uint64
	EscalatedSignature *string
	EscalatedIndex     *uint64
	Headroom           bool
}

func checkAutoDemand(t *testing.T, c autoParityCall) {
	t.Helper()
	var args struct {
		Config struct {
			Policy          catalog.PolicyConfig
			ActivityRouting contract.ActivityRouting
		}
		State nativeDemandState
		Facts struct {
			HistoryMeasured                *bool
			DownAllowed, MidTurn, Progress bool
			Failure                        *turn.Failure
		}
		Advice *struct {
			Choice        contract.Tier
			Probabilities contract.TierProbabilities
			Continuation  *contract.Probability
			Activity      *struct {
				Choice        contract.Activity
				Probabilities map[contract.Activity]float64
			}
			Phase *struct {
				Choice        contract.PhaseChoice
				Probabilities map[contract.PhaseChoice]float64
			}
		}
		BoundedExecute bool
		Pin            json.RawMessage
		PinDiscount    float64
	}
	var want struct {
		Raw       uint8
		Level     float64
		Reason    string
		Escalated bool
		State     nativeDemandState
	}
	decodeParity(t, c.LegacyInput, &args)
	decodeParity(t, c.Golden, &want)
	state, p := args.State, args.Config.Policy
	if len(args.Pin) > 0 && string(args.Pin) != "null" {
		var tier contract.Tier
		var raw int
		if err := json.Unmarshal(args.Pin, &raw); err != nil {
			decodeParity(t, args.Pin, &tier)
			raw = rank(tier)
		}
		got := requirement(float64(raw)-args.PinDiscount, contract.ModeBalanced)
		if raw != int(want.Raw) || got != want.Level || want.Reason != "pinned" || want.State.Turn != state.Turn {
			t.Errorf("pin demand %d at %g, want %s", raw, got, c.Golden)
		}
		return
	}
	a := autoPolicy{table: table{p: p, point: contract.ReasonNewAsk, openLoop: args.Facts.MidTurn, downAllowed: args.Facts.DownAllowed}}
	a.vote.T = state.Turn
	a.vote.M = 1
	if args.Facts.HistoryMeasured != nil && !*args.Facts.HistoryMeasured {
		a.vote.M = 0
	}
	a.fail = contract.Failure{Esc: state.EscalatedSignature, Idx: state.EscalatedIndex, Hold: state.HoldUntilTurn}
	a.in.Failure, a.in.Progress = args.Facts.Failure, args.Facts.Progress
	voteCap := max(p.UpgradeVotes, p.DowngradeVotes)
	if voteCap < 0 {
		t.Fatalf("negative vote cap in parity fixture: %d", voteCap)
	}
	cap := uint64(voteCap) // #nosec G115 -- The preceding bounds check fails the test for negative caps.
	// The native helper stores only relative order, not request sequence.
	n := max(state.Turn, uint64(len(state.Votes))) + 1
	a.in.Scope.N = &n
	for i, v := range state.Votes {
		if v >= 0 && v < 4 {
			a.vote.L = append(a.vote.L, contract.VoteEntry{Tier: tiers()[v], N: n - uint64(len(state.Votes)-i), K: cap}) // #nosec G115 -- i is an index in state.Votes, so len(state.Votes)-i is positive.
		}
	}
	d := Decision{Auto: &AutoDecision{}, VoteCap: cap, Clock: state.Turn}
	if v := args.Advice; v != nil {
		a.advice = &contract.ClassifierRating{Tier: v.Choice, P: v.Probabilities, Continuation: contract.Nullable[contract.Probability]{Value: v.Continuation}}
		if v.Activity != nil && args.Config.ActivityRouting == contract.ActivityRoutingOn && v.Activity.Probabilities[v.Activity.Choice] >= p.ActivityMass {
			d.Auto.Advice = &AutoAdvice{Activity: v.Activity.Choice}
			if v.Phase != nil && v.Phase.Probabilities[v.Phase.Choice] >= p.ActivityMass {
				d.Auto.Advice.Phase = v.Phase.Choice
			}
		}
	}
	got := a.advance(d, state.Demand, state.Headroom)
	level := float64(got.raw) - got.discount(args.BoundedExecute, false)
	if got.raw != want.Raw || level != want.Level || got.outcome != want.Reason || got.clock != want.State.Turn || (got.escalation != nil) != want.Escalated {
		t.Errorf("advance got demand=%d level=%g outcome=%s clock=%d escalation=%t want %s", got.raw, level, got.outcome, got.clock, got.escalation != nil, c.Golden)
	}
	if got.escalation != nil && got.escalation.Hold != want.State.HoldUntilTurn {
		t.Errorf("hold=%d, want %d", got.escalation.Hold, want.State.HoldUntilTurn)
	}
}

func presentJSON(raw json.RawMessage) bool {
	return len(raw) != 0 && string(raw) != "null"
}

func decodeParity(t *testing.T, b json.RawMessage, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("invalid vector: %v", err)
	}
}

func checkAutoStage(t *testing.T, c autoParityCall, keys map[string]string) bool {
	t.Helper()
	switch c.Fn {
	case "selectTarget":
		checkAutoTarget(t, c)
	case "advanceDemand":
		checkAutoDemand(t, c)
	case "takeAutoAdvice":
		checkAutoAdvice(t, c)
	case "autoCatalogKey", "assessCandidates", "initialIncumbentState", "decideMove":
		if len(c.Catalog) == 0 {
			return false
		}
		in := c.Input
		var err error
		in.Catalog, err = catalog.Parse(c.Catalog)
		if err != nil {
			t.Fatalf("%s catalog: %v", c.Fn, err)
		}
		in.Cost = func(x CostInput) CostEstimate {
			return c.CostInputs[parityJSON([2]string{string(x.Move.Alias), string(x.Move.Effort)})]
		}
		a := newAuto(in, false)
		a.activity = contract.Activity(value(a.saved.Act))
		a.incumbentRoute()
		switch c.Fn {
		case "autoCatalogKey":
			var old string
			decodeParity(t, c.Golden, &old)
			current := a.fingerprint()
			for oldKey, key := range keys {
				if (oldKey == old) != (key == current) {
					t.Fatal("catalog change equivalence differs from native")
				}
			}
			keys[old] = current
		case "initialIncumbentState":
			var want struct {
				Demand       uint8
				RoutedDemand float64
			}
			decodeParity(t, c.Golden, &want)
			got := float64(a.baseline)
			if a.gate(a.current) == "" {
				if cap := a.capability(a.current); cap != nil {
					got = *cap
				}
			}
			if got != want.RoutedDemand || a.baseline != want.Demand {
				t.Fatalf("initial demand %d/%g, want %+v", a.baseline, got, want)
			}
		case "assessCandidates":
			var want []nativeCandidate
			decodeParity(t, c.Golden, &want)
			got := a.candidates(false, false)
			for _, w := range want {
				if !w.Selectable {
					continue
				}
				i := slices.IndexFunc(got, func(c autoCandidate) bool {
					return c.route.Alias == w.Route.Model && c.route.Effort == neutral(w.Route.Effort)
				})
				capability := w.Capability
				if capability == nil {
					m, _ := in.Catalog.Model(w.Route.Model)
					capability = new(m.TierCapability) // D57 replaces an unrated selectable pair with its tier fallback.
				}
				if i < 0 || !reflect.DeepEqual(got[i].capability, capability) {
					t.Errorf("candidate %v capability differs", w.Route)
					continue
				}
				if j := slices.IndexFunc(c.EligibilityExclusions, func(e autoEligibilityExclusion) bool {
					return e.Route.Model == w.Route.Model && neutral(e.Route.Effort) == neutral(w.Route.Effort)
				}); j >= 0 {
					e := c.EligibilityExclusions[j]
					if e.Why == "" || e.Ref == "" || w.Eligible || got[i].gate != "" {
						t.Errorf("unexpected or undocumented eligibility exclusion: %+v; native eligible=%t, gateway gate=%q", e, w.Eligible, got[i].gate)
					}
				} else if (got[i].gate == "") != w.Eligible {
					t.Errorf("candidate %v: gateway gate %q, native eligible=%t", w.Route, got[i].gate, w.Eligible)
				}
			}
		case "decideMove":
			checkAutoMove(t, a, c)
		}
	default:
		return false
	}
	return true
}

func neutral(e *contract.Effort) contract.Effort {
	if e == nil {
		return contract.EffortNone
	}
	return *e
}

func checkAutoMove(t *testing.T, a autoPolicy, c autoParityCall) {
	t.Helper()
	var args struct {
		Candidates []nativeCandidate
		State      struct {
			RoutedDemand        float64
			Turn, HoldUntilTurn uint64
		}
		DemandResult struct {
			Raw                 uint8
			Level               float64
			Escalated, Headroom bool
		}
		Target struct {
			Route       *nativePair
			Reason      string
			Requirement float64
		}
		ChangeCause     *contract.ChangeCause
		Startup         bool
		IncumbentOrigin string
		Facts           struct{ MidTurn bool }
		Advice          *struct {
			Choice        contract.Tier
			Probabilities contract.TierProbabilities
			Continuation  *contract.Probability
		}
	}
	var want struct {
		Move     bool
		Reason   string
		Route    *nativePair
		Evidence *nativeMoveEvidence
	}
	decodeParity(t, c.LegacyInput, &args)
	decodeParity(t, c.Golden, &want)
	if args.Target.Route == nil {
		if outcome, accept := a.decideAutoMove(nil, nil, autoDemand{}, 0, 0, false, false, nil, ""); want.Move || want.Reason != outcome || accept {
			t.Fatalf("invalid no-route oracle %s", c.Golden)
		}
		return
	}
	current := slices.IndexFunc(args.Candidates, func(c nativeCandidate) bool { return c.Incumbent })
	target := slices.IndexFunc(args.Candidates, func(c nativeCandidate) bool {
		return c.Route.Model == args.Target.Route.Model && value(c.Route.Effort) == value(args.Target.Route.Effort)
	})
	if current < 0 || target < 0 {
		t.Fatal("missing candidate snapshot")
	}
	choice := args.Candidates[target].candidate()
	choice.route = a.selection(choice.route.Alias, neutral(args.Candidates[target].Route.Effort), "")
	choice.cost = a.cost(choice.route)
	a.currentCap = args.Candidates[current].Capability
	a.openLoop = args.Facts.MidTurn
	if args.IncumbentOrigin == "external-fallback" {
		a.saved.FB.Value = new(uint64(1))
	}
	if v := args.Advice; v != nil {
		a.advice = &contract.ClassifierRating{Tier: v.Choice, P: v.Probabilities, Continuation: contract.Nullable[contract.Probability]{Value: v.Continuation}}
	}
	if !args.Startup {
		a.saved.Demand = &args.DemandResult.Raw
	}
	d := Decision{Auto: &AutoDecision{Requirement: args.Target.Requirement}, Estimate: &Estimate{Cost: choice.cost}, Reason: contract.ReasonNewAsk}
	r := autoDemand{raw: args.DemandResult.Raw, held: args.State.Turn <= args.State.HoldUntilTurn}
	seeking := args.DemandResult.Escalated || args.DemandResult.Headroom || args.Target.Reason == "escalation"
	proposed := &choice
	if args.Target.Reason == string(AutoExhausted) {
		proposed = nil
		seeking = true
	}
	outcome, accept := a.decideAutoMove(&d, proposed, r, args.State.RoutedDemand, args.DemandResult.Level, args.Candidates[current].Eligible, seeking, args.ChangeCause, "")
	served := a.current
	if accept {
		served = choice.route
	}
	if outcome != want.Reason || (accept && outcome != "same-route") != want.Move || want.Route == nil || served.Alias != want.Route.Model || served.Effort != neutral(want.Route.Effort) {
		t.Fatalf("move got %v/%s %v, want %s", served.Alias, served.Effort, outcome, c.Golden)
	}
	checkAutoMoveEvidence(t, d.Estimate, want.Evidence)
}

type nativeMoveEvidence struct{ TaxUSD, Threshold, Mass *float64 }

func checkAutoMoveEvidence(t *testing.T, got *Estimate, e *nativeMoveEvidence) {
	t.Helper()
	if e == nil {
		return
	}
	if got == nil {
		t.Errorf("missing move evidence: %+v", e)
		return
	}
	for _, v := range []struct {
		name string
		got  float64
		want *float64
	}{
		{"tax", got.TaxUSD, e.TaxUSD}, {"threshold", got.Threshold, e.Threshold}, {"mass", got.Mass, e.Mass},
	} {
		if v.want != nil && math.Abs(v.got-*v.want) > 1e-9 {
			t.Errorf("move %s: got %g want %g", v.name, v.got, *v.want)
		}
	}
}

func checkAutoAdvice(t *testing.T, c autoParityCall) {
	t.Helper()
	var parts [3]json.RawMessage
	decodeParity(t, c.LegacyInput, &parts)
	var cfg struct {
		ActivityRouting contract.ActivityRouting
		Policy          catalog.PolicyConfig
	}
	var in struct {
		Activity *struct {
			Choice        contract.Activity
			Probabilities map[contract.Activity]contract.Probability
		}
		Phase *struct {
			Choice        contract.PhaseChoice
			Probabilities map[contract.PhaseChoice]contract.Probability
		}
	}
	var want struct {
		Activity       contract.Activity
		BoundedExecute bool
	}
	decodeParity(t, parts[0], &cfg)
	decodeParity(t, parts[2], &in)
	decodeParity(t, c.Golden, &want)
	a := contract.ClassifierRating{}
	if in.Activity != nil {
		a.Act, a.Conf = in.Activity.Choice, in.Activity.Probabilities[in.Activity.Choice]
	}
	if in.Phase != nil {
		a.Phase.Value = &contract.Phase{Choice: in.Phase.Choice, P: in.Phase.Probabilities[in.Phase.Choice]}
	}
	g := testCatalog(t, func(m map[string]any) { m["activityRouting"] = cfg.ActivityRouting })
	got := acceptAdvice(g, cfg.Policy, &a)
	if got.Activity != want.Activity || (got.Activity != "" && got.Phase == contract.PhaseExecute) != want.BoundedExecute {
		t.Fatalf("activity got %+v want %+v", got, want)
	}
}
