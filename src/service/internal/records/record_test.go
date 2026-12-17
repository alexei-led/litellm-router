package records

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

const (
	tenant     Tenant     = "tenant-test"
	decisionID DecisionID = "018bcfe5-6800-7000-8000-000000000002"
	attemptID  AttemptID  = "018bcfe5-6800-7000-8000-000000000003"
	digest                = "7dfe9e669bc0a5695af7fd847b02752489037e1e67a722dfe77b9d82a6a29ff9"
)

func testClock() time.Time { return time.UnixMilli(1700000000000) }

func testDecision() Decision {
	return Decision{
		Tenant: tenant, DecisionID: decisionID, AttemptID: attemptID, ScopeHash: digest,
		CallID: new(CallID("call-test")), Point: PointNewAsk,
		Rating: &Rating{Tier: contract.TierLow, Conf: .8, Act: contract.ActivityCode,
			P:            contract.TierProbabilities{Micro: .1, Low: .8, Medium: .05, High: .04, Uncertain: .01},
			Continuation: new(contract.Probability(.2)), Phase: &contract.Phase{Choice: contract.PhaseProduce, P: .9}},
		Engine: contract.RolloutTable, Rollout: contract.RolloutShadow,
		Table: &Route{Alias: "small", Effort: "low"}, Auto: &Route{Alias: "large", Effort: "high"},
		Selected: &Route{Alias: "default", Effort: "none"}, PT: true, PrimaryReason: contract.ReasonShadow,
		SecondaryReasons: map[contract.Reason]uint32{contract.ReasonNewAsk: 2, contract.ReasonCostUnknown: 1},
		Cost:             CostArms{StayUSD: .5, MoveUSD: .25, Unknown: true},
		Classifier:       &ClassifierCall{LatencyMS: 11, Outcome: ClassifierOK},
	}
}

func testOutcome() contract.Outcome {
	return contract.Outcome{Receipt: "EXAMPLE_TOKEN receipt", Kind: contract.OutcomeApplyRejected,
		Served: &contract.Served{ModelGroup: "router/mock", ModelID: "deployment-test", APIBase: "https://example.invalid/EXAMPLE_TOKEN?secret=synthetic"},
		Status: new(int64(403)), ErrorClass: new("permission_denied"), Usage: &contract.Usage{Input: 4, Output: 3, CacheRead: 2, CacheWrite: 1},
		TTFTMS: new(int64(20)), OutputFingerprint: new(digest), RejectCheck: new(7)}
}

func testAttempt() contract.Attempt {
	return contract.Attempt{Receipt: "EXAMPLE_TOKEN receipt", ModelGroup: "router/mock", ModelID: "deployment-test",
		Status: new(int64(500)), FallbackDepth: new(1), ErrorClass: new("server")}
}

func mustRecord(t *testing.T, r Record, err error) Record {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRecordFieldsAreAllowlisted(t *testing.T) {
	t.Parallel()
	allowed := map[reflect.Type]bool{}
	for _, typ := range []any{
		recordType(""), Tenant(""), Alias(""), ModelID(""), ModelGroup(""), CallID(""), DecisionID(""), AttemptID(""),
		ScopeHash(""), FingerprintHash(""), Point(""), ClassifierOutcome(""), ErrorClass(""),
		contract.Tier(""), contract.Activity(""), contract.PhaseChoice(""), contract.StateEffort(""), contract.Reason(""),
		contract.RolloutEngine(""), contract.RolloutState(""), contract.OutcomeKind(""),
	} {
		allowed[reflect.TypeOf(typ)] = true
	}
	var check func(reflect.Type, string)
	check = func(typ reflect.Type, path string) {
		switch typ.Kind() {
		case reflect.String:
			if !allowed[typ] {
				t.Errorf("%s: unexpected string type %v", path, typ)
			}
		case reflect.Pointer:
			check(typ.Elem(), path)
		case reflect.Map:
			check(typ.Key(), path+".key")
			check(typ.Elem(), path+".value")
		case reflect.Struct:
			for f := range typ.Fields() {
				check(f.Type, path+"."+f.Name)
			}
		case reflect.Bool, reflect.Int, reflect.Int64, reflect.Uint32, reflect.Float64:
		default:
			t.Errorf("%s: unexpected field type %v", path, typ)
		}
	}
	check(reflect.TypeFor[Record](), "Record")
	check(reflect.TypeFor[header](), "header")
}

func TestPlantedTextRejected(t *testing.T) {
	t.Parallel()
	decision := func(set func(*Decision, string)) func(string) (Record, error) {
		return func(s string) (Record, error) { d := testDecision(); set(&d, s); return NewDecision(d, testClock) }
	}
	outcome := func(set func(*contract.Outcome, string)) func(string) (Record, error) {
		return func(s string) (Record, error) {
			o := testOutcome()
			set(&o, s)
			return NewOutcome(tenant, decisionID, attemptID, o, false)
		}
	}
	attempt := func(set func(*contract.Attempt, string)) func(string) (Record, error) {
		return func(s string) (Record, error) {
			a := testAttempt()
			set(&a, s)
			return NewAttempt(tenant, decisionID, attemptID, a, false)
		}
	}
	for _, tc := range []struct {
		name  string
		build func(string) (Record, error)
	}{
		{"decision/tenant", decision(func(d *Decision, s string) { d.Tenant = Tenant(s) })},
		{"decision/decision_id", decision(func(d *Decision, s string) { d.DecisionID = DecisionID(s) })},
		{"decision/attempt_id", decision(func(d *Decision, s string) { d.AttemptID = AttemptID(s) })},
		{"decision/call_id", decision(func(d *Decision, s string) { d.CallID = new(CallID(s)) })},
		{"decision/scope_hash", decision(func(d *Decision, s string) { d.ScopeHash = ScopeHash(s) })},
		{"decision/table", decision(func(d *Decision, s string) { d.Table.Alias = Alias(s) })},
		{"decision/auto", decision(func(d *Decision, s string) { d.Auto.Alias = Alias(s) })},
		{"decision/selected", decision(func(d *Decision, s string) { d.Selected.Alias = Alias(s) })},
		{"outcome/tenant", func(s string) (Record, error) {
			return NewOutcome(Tenant(s), decisionID, attemptID, testOutcome(), false)
		}},
		{"outcome/decision_id", func(s string) (Record, error) {
			return NewOutcome(tenant, DecisionID(s), attemptID, testOutcome(), false)
		}},
		{"outcome/attempt_id", func(s string) (Record, error) {
			return NewOutcome(tenant, decisionID, AttemptID(s), testOutcome(), false)
		}},
		{"outcome/model_group", outcome(func(o *contract.Outcome, s string) { o.Served.ModelGroup = s })},
		{"outcome/model_id", outcome(func(o *contract.Outcome, s string) { o.Served.ModelID = s })},
		{"outcome/fingerprint", outcome(func(o *contract.Outcome, s string) { o.OutputFingerprint = &s })},
		{"attempt/tenant", func(s string) (Record, error) {
			return NewAttempt(Tenant(s), decisionID, attemptID, testAttempt(), false)
		}},
		{"attempt/decision_id", func(s string) (Record, error) {
			return NewAttempt(tenant, DecisionID(s), attemptID, testAttempt(), false)
		}},
		{"attempt/attempt_id", func(s string) (Record, error) {
			return NewAttempt(tenant, decisionID, AttemptID(s), testAttempt(), false)
		}},
		{"attempt/model_group", attempt(func(a *contract.Attempt, s string) { a.ModelGroup = s })},
		{"attempt/model_id", attempt(func(a *contract.Attempt, s string) { a.ModelID = s })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, text := range []string{"write some code", "hello\nworld", strings.Repeat("x", 2000), "<system-reminder>"} {
				r, err := tc.build(text)
				if r.valid() || !errors.Is(err, ErrInvalidRecord) || strings.Contains(err.Error(), text) {
					t.Fatal("invalid input escaped validation or was echoed")
				}
			}
		})
	}
}

func TestDecisionValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*Decision)
	}{
		{"point", func(d *Decision) { d.Point = "unknown" }},
		{"rating tier", func(d *Decision) { d.Rating.Tier = "unknown" }},
		{"rating confidence", func(d *Decision) { d.Rating.Conf = contract.Probability(math.NaN()) }},
		{"rating activity", func(d *Decision) { d.Rating.Act = "unknown" }},
		{"tier sum", func(d *Decision) { d.Rating.P.Uncertain = 0 }},
		{"continuation", func(d *Decision) { *d.Rating.Continuation = 2 }},
		{"phase", func(d *Decision) { d.Rating.Phase.Choice = "unknown" }},
		{"engine", func(d *Decision) { d.Engine = "unknown" }},
		{"rollout", func(d *Decision) { d.Rollout = "unknown" }},
		{"effort", func(d *Decision) { d.Table.Effort = "unknown" }},
		{"empty proposal effort", func(d *Decision) { d.Table.Effort = "" }},
		{"unknown selected effort", func(d *Decision) { d.Selected.Effort = "unknown" }},
		{"primary reason", func(d *Decision) { d.PrimaryReason = "unknown" }},
		{"secondary reason", func(d *Decision) { d.SecondaryReasons["unknown"] = 1 }},
		{"bad cost", func(d *Decision) { d.Cost.StayUSD = math.Inf(1) }},
		{"negative cost", func(d *Decision) { d.Cost.MoveUSD = -1 }},
		{"classifier outcome", func(d *Decision) { d.Classifier.Outcome = "unknown" }},
		{"classifier latency", func(d *Decision) { d.Classifier.LatencyMS = -1 }},
		{"uppercase hash", func(d *Decision) { d.ScopeHash = ScopeHash(strings.ToUpper(digest)) }},
		{"UUIDv4", func(d *Decision) { d.DecisionID = "018bcfe5-6800-4000-8000-000000000002" }},
		{"UUID variant", func(d *Decision) { d.AttemptID = "018bcfe5-6800-7000-c000-000000000003" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testDecision()
			tc.change(&d)
			if _, err := NewDecision(d, testClock); !errors.Is(err, ErrInvalidRecord) {
				t.Fatalf("expected invalid record, got %v", err)
			}
		})
	}
	if _, err := NewDecision(testDecision(), nil); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("missing clock: %v", err)
	}
}

func TestIdentifierBoundary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"", false}, {"a", true}, {"AZaz09._:@/-+", true}, {strings.Repeat("x", 128), true}, {strings.Repeat("x", 129), false},
		{"a\x00b", false}, {"a b", false}, {"café", false}, {"invalid\\path", false},
	} {
		d := testDecision()
		d.Tenant = Tenant(tc.value)
		got, err := NewDecision(d, testClock)
		if (err == nil) != tc.ok || got.valid() != tc.ok {
			t.Errorf("tenant %q: valid = %t, error = %v, want valid = %t", tc.value, got.valid(), err, tc.ok)
		}
	}
}

func TestEventValidation(t *testing.T) {
	t.Parallel()
	o := testOutcome()
	o.Kind = "unknown"
	if _, err := NewOutcome(tenant, decisionID, attemptID, o, false); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("kind: %v", err)
	}
	for _, check := range []int{0, 8} {
		o = testOutcome()
		o.RejectCheck = &check
		if _, err := NewOutcome(tenant, decisionID, attemptID, o, false); !errors.Is(err, ErrInvalidRecord) {
			t.Fatalf("reject check: %v", err)
		}
	}
	a := testAttempt()
	a.FallbackDepth = new(2)
	if _, err := NewAttempt(tenant, decisionID, attemptID, a, false); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("fallback depth: %v", err)
	}
	for _, tc := range []struct {
		raw  *string
		want *ErrorClass
	}{
		{nil, nil}, {new("overload"), new(ErrorOverload)}, {new("rate_limit"), new(ErrorRateLimit)}, {new("server"), new(ErrorServer)},
		{new("not_found"), new(ErrorNotFound)}, {new("authentication"), new(ErrorAuthentication)}, {new("permission_denied"), new(ErrorPermissionDenied)},
		{new("invalid_request"), new(ErrorInvalidRequest)}, {new("other"), new(ErrorOther)}, {new("EXAMPLE_TOKEN synthetic"), new(ErrorOther)},
	} {
		o = contract.Outcome{Kind: contract.OutcomeFailure, ErrorClass: tc.raw}
		a = testAttempt()
		a.FallbackDepth = nil
		a.ErrorClass = tc.raw
		r, err := NewOutcome(tenant, decisionID, attemptID, o, false)
		out := mustRecord(t, r, err)
		r, err = NewAttempt(tenant, decisionID, attemptID, a, true)
		hop := mustRecord(t, r, err)
		if !reflect.DeepEqual(out.outcome.ErrorClass, tc.want) || !reflect.DeepEqual(hop.attempt.ErrorClass, tc.want) || out.outcome.Served != nil || hop.attempt.FallbackDepth != nil || !hop.attempt.Duplicate {
			t.Fatalf("unexpected event for %v", tc.raw)
		}
	}
}

func TestJSONLGolden(t *testing.T) {
	t.Parallel()
	d, o, a := testDecision(), testOutcome(), testAttempt()
	r, err := NewDecision(d, testClock)
	dec := mustRecord(t, r, err)
	r, err = NewOutcome(tenant, decisionID, attemptID, o, true)
	out := mustRecord(t, r, err)
	r, err = NewAttempt(tenant, decisionID, attemptID, a, false)
	hop := mustRecord(t, r, err)

	// Caller-owned pointers/maps can change before the background write.
	*d.CallID = "EXAMPLE_TOKEN mutable"
	d.Selected.Alias = "mutable"
	d.Table.Alias = "mutable"
	d.Auto.Alias = "mutable"
	d.SecondaryReasons["prompt text"] = 1
	d.Classifier.Outcome = "mutable"
	d.Rating.Phase.Choice = "mutable"
	*d.Rating.Continuation = 3
	*o.OutputFingerprint = "mutable"
	o.Served.ModelID = "mutable"
	*o.ErrorClass = "mutable"
	o.Usage.Input = -1
	*a.Status = 401
	*a.FallbackDepth = 0

	var got bytes.Buffer
	if err := JSONL(&got).Write(t.Context(), []Record{dec, out, hop}); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/records.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("got:\n%s\nwant:\n%s", got.Bytes(), want)
	}
	lines := bytes.Split(bytes.TrimSuffix(got.Bytes(), []byte("\n")), []byte("\n"))
	for i, want := range []any{dec.decision, out.outcome, hop.attempt} {
		decoded := reflect.New(reflect.TypeOf(want).Elem()).Interface()
		if err := json.Unmarshal(lines[i], decoded); err != nil || !reflect.DeepEqual(decoded, want) {
			t.Fatalf("line %d did not round-trip: %v", i, err)
		}
	}
}
