package contract_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

const probabilities = `{"micro":0,"low":1,"medium":0,"high":0,"uncertain":0}`
const advice = `"tier":"low","act":"code","conf":0,"p":` + probabilities
const rate = `{"n":0,` + advice + `,"cont":null,"phase":null,"obs":null,"at":0,"t":0,"k":1}`
const uuid = "018bcfe5-6800-7000-8000-000000000000"

func roundTrip[T any](text string) (string, error) {
	v, err := contract.Decode[T]([]byte(text))
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(v)
	return string(data), err
}

func checkPath(t *testing.T, err error, path string) {
	t.Helper()
	var detail *contract.ValidationError
	if !errors.Is(err, contract.ErrInvalidRequest) || !errors.As(err, &detail) || detail.Path != path {
		t.Fatalf("want invalid request at %s, got %v", path, err)
	}
}

func TestAutoPinProposalRoundTrip(t *testing.T) {
	const pin = `{"pin":{"m":"route-small","e":"none","d":"mock","seq":4,"tier":null`
	for _, suffix := range []string{`}}`, `,"proposal":{"n":4,"ce":2}}}`} {
		text := pin + suffix
		if got, err := roundTrip[contract.ScopeSnapshot](text); err != nil || got != text {
			t.Fatalf("round trip %s: %s, %v", text, got, err)
		}
	}
}

func TestOutputObservationValidation(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		valid     bool
	}{
		{"valid", `{"output":{"sample":{"at":1,"out":0}}}`, true},
		{"negative output", `{"output":{"sample":{"at":1,"out":-1}}}`, false},
		{"missing output", `{"output":{"sample":{"at":1}}}`, false},
		{"over limit", `{"output":{"a":{"at":1,"out":1},"b":{"at":1,"out":1},"c":{"at":1,"out":1},"d":{"at":1,"out":1},"e":{"at":1,"out":1}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := contract.Decode[contract.ScopeSnapshot]([]byte(tc.raw))
			if (err == nil) != tc.valid {
				t.Fatalf("decode error = %v, valid = %t", err, tc.valid)
			}
		})
	}
}

func TestPresence(t *testing.T) {
	for _, tc := range []struct {
		name, base, field, value string
		roundTrip                func(string) (string, error)
		absent, null             bool
	}{
		{"advice-continuation", "{" + advice + "}", "continuation", "0", roundTrip[contract.ClassifierRating], true, true},
		{"advice-phase", "{" + advice + "}", "phase", `{"choice":"execute","p":0}`, roundTrip[contract.ClassifierRating], true, true},
		{"lease-ok", `{"a":"` + uuid + `","exp":0}`, "ok", "1", roundTrip[contract.Lease], true, false},
		{"rate-due", rate, "due", "true", roundTrip[contract.Rate], true, false},
		{"identity-session", `{"tenant":"","group":"","principal":"","child":""}`, "session", `""`, roundTrip[contract.Identity], false, true},
		{"attempt-depth", `{"receipt":"","model_group":"","model_id":"","status":null,"error_class":null}`, "fallback_depth", "1", roundTrip[contract.Attempt], false, true},
		{"patch-value", `{"op":"set","path":"/thinking"}`, "value", `{"x":false}`, roundTrip[contract.Patch], false, true},
		{"empty-array", `{"messages":[],"max_tokens":0}`, "tools", "[]", roundTrip[contract.Projection], true, false},
		{"empty-map", `{}`, "cache", "{}", roundTrip[contract.ScopeSnapshot], true, false},
	} {
		for _, state := range []struct {
			name, raw string
			valid     bool
		}{{"absent", "", tc.absent}, {"null", "null", tc.null}, {"value", tc.value, true}} {
			t.Run(tc.name+"/"+state.name, func(t *testing.T) {
				var object map[string]json.RawMessage
				if err := json.Unmarshal([]byte(tc.base), &object); err != nil {
					t.Fatal(err)
				}
				if state.raw != "" {
					object[tc.field] = json.RawMessage(state.raw)
				}
				input, err := json.Marshal(object)
				if err != nil {
					t.Fatal(err)
				}
				got, err := tc.roundTrip(string(input))
				if !state.valid {
					checkPath(t, err, tc.field)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				var result map[string]json.RawMessage
				if err := json.Unmarshal([]byte(got), &result); err != nil {
					t.Fatal(err)
				}
				if string(result[tc.field]) != state.raw {
					t.Errorf("%s = %s, want %s", tc.field, result[tc.field], state.raw)
				}
			})
		}
	}
}

func TestDecodeBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, input, path string
		decode            func(string) (string, error)
	}{
		{"trailing", `{"error":"invalid_request"} {}`, "$", roundTrip[contract.Error]},
		{"duplicate-objects", `{"request":{"thinking":123},"request":{"messages":[],"max_tokens":0},"attempt_id":"` + uuid + `","call_id":null,"protocol":"anthropic-messages","requested_model":"router/auto","identity":{"tenant":"","group":"","principal":"","session":null,"child":""},"allowed_models":[]}`, "$", roundTrip[contract.RouteRequest]},
		{"wrong-case", `{"error":"invalid_request","Error":"unavailable"}`, "Error", roundTrip[contract.Error]},
		{"max-tokens-exponent", `{"messages":[],"max_tokens":1e3}`, "max_tokens", roundTrip[contract.Projection]},
		{"max-tokens-overflow", `{"messages":[],"max_tokens":9223372036854775808}`, "max_tokens", roundTrip[contract.Projection]},
		{"null-collection", `{"messages":null,"max_tokens":0}`, "messages", roundTrip[contract.Projection]},
		{"bad-open-shape", `{"messages":[],"max_tokens":0,"thinking":[]}`, "thinking", roundTrip[contract.Projection]},
		{"tool-result-length", `{"type":"tool_result","tool_use_id":"","is_error":false,"text":"` + strings.Repeat("é", 8001) + `"}`, "text", roundTrip[contract.Block]},
		{"system-length", `{"messages":[],"max_tokens":0,"system":[{"type":"text","text":"` + strings.Repeat("é", 4001) + `"}]}`, "system[0].text", roundTrip[contract.Projection]},
		{"variant-extra", `{"type":"image","text":""}`, "text", roundTrip[contract.Block]},
		{"missing-run-ordinal", `{"run":{"d":"d","m":"m","e":"none"}}`, "run.o", roundTrip[contract.ScopeSnapshot]},
		{"negative-run-ordinal", `{"run":{"d":"d","o":-1,"m":"m","e":"none"}}`, "run.o", roundTrip[contract.ScopeSnapshot]},
		{"bad-bit", `{"rd":2}`, "rd", roundTrip[contract.ScopeSnapshot]},
		{"review-needs-count", strings.Replace(rate, `"t":0`, `"t":null`, 1), "obs", roundTrip[contract.Rate]},
		{"ordinary-rating-forbids-count", strings.Replace(rate, `"obs":null`, `"obs":0`, 1), "obs", roundTrip[contract.Rate]},
		{"due-false", strings.TrimSuffix(rate, "}") + `,"due":false}`, "due", roundTrip[contract.Rate]},
		{"auto-partial", `{"act":null,"seq":0}`, "demand", roundTrip[contract.AutoState]},
		{"auto-conflicting", `{"tmp":0,"accept":0}`, "accept", roundTrip[contract.AutoPending]},
		{"auto-demand-group", `{"demand":0}`, "n", roundTrip[contract.AutoPending]},
		{"auto-demand-headroom", `{"n":0,"demand":0,"headroom":true,"demandCause":"classifier"}`, "headroom", roundTrip[contract.AutoPending]},
		{"auto-rank-step", `{"accept":0.1}`, "accept", roundTrip[contract.AutoPending]},
		{"bad-pending-key", `{"pend":{"invalid":{"m":"m","e":"none","d":"d","seq":0,"exp":0,"c":0,"tier":null}}}`, "pend", roundTrip[contract.ScopeSnapshot]},
	} {
		t.Run(tc.name, func(t *testing.T) { _, err := tc.decode(tc.input); checkPath(t, err, tc.path) })
	}
}

func TestTupleCodecs(t *testing.T) {
	digest := strings.Repeat("f", 64)
	for _, tc := range []struct {
		name, valid, short, long, wrongType, null string
		newValue                                  func() any
	}{
		{"vote-entry", `["low",0,1]`, `["low",0]`, `["low",0,1,2]`, `["low","0",1]`, `[null,0,1]`, func() any { return new(contract.VoteEntry) }},
		{"vote-route", `["m","none"]`, `["m"]`, `["m","none",0]`, `["m",0]`, `["m",null]`, func() any { return new(contract.VoteRoute) }},
		{"provenance", `[0,"p","d","` + digest + `"]`, `[0,"p","` + digest + `"]`, `[0,"p","d","` + digest + `",0]`, `["0","p","d","` + digest + `"]`, `[0,"p",null,"` + digest + `"]`, func() any { return new(contract.Provenance) }},
		{"failure-seen", `["1",null]`, `["1"]`, `["1",0,0]`, `["1","0"]`, `[null,0]`, func() any { return new(contract.FailureSeen) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := tc.newValue()
			if err := json.Unmarshal([]byte(tc.valid), v); err != nil {
				t.Fatal(err)
			}
			for _, input := range []string{tc.short, tc.long, tc.wrongType, tc.null, `null`, `{}`} {
				if err := json.Unmarshal([]byte(input), v); !errors.Is(err, contract.ErrInvalidRequest) {
					t.Errorf("accepted %s: %v", input, err)
				}
			}
			got, err := json.Marshal(v)
			if err != nil || string(got) != tc.valid {
				t.Fatalf("got %s, %v; want %s", got, err, tc.valid)
			}
		})
	}
	_, err := contract.Decode[contract.Vote]([]byte(`{"l":[["low",null,1]],"reset_n":0,"t":0,"m":0,"dwell":0,"route":null,"from":0}`))
	checkPath(t, err, "l[0][1]")
}

func TestValidateConstructedValues(t *testing.T) {
	bad := contract.Patch{Op: contract.PatchRemove, Path: contract.PathThinking, Value: json.RawMessage(`null`)}
	checkPath(t, bad.Validate(), "value")
	good := contract.Patch{Op: contract.PatchSet, Path: contract.PathThinking, Value: json.RawMessage(`null`)}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	probability := contract.TierProbabilities{Low: 1 - 4e-13}
	if err := probability.Validate(); err != nil {
		t.Fatal(err)
	}
	probability.Low = 1 - 2e-12
	checkPath(t, probability.Validate(), "$")
}

func TestAutoStatePresence(t *testing.T) {
	const base = `{"demand":0,"headroom":false,"demandCause":"classifier","routedDemand":0,"seq":0,"act":null,"be":false,"obs":0}`
	hash := strings.Repeat("a", 64)
	fields := map[string]string{
		"mode": `"cost"`, "cat": `"` + hash + `"`, "cc": `"mode"`,
		"ce": `{"n":0,"mode":"cost","cat":"` + hash + `"}`, "fb": `0`, "ep": `0`,
		"tmp": `{"n":0,"tier":"micro","kw":null,"discount":0,"pin":null}`,
	}
	for key, value := range fields {
		t.Run(key, func(t *testing.T) {
			var input map[string]json.RawMessage
			if err := json.Unmarshal([]byte(base), &input); err != nil {
				t.Fatal(err)
			}
			for field := range fields {
				input[field] = json.RawMessage("null")
			}
			encode := func() string {
				t.Helper()
				data, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			for _, raw := range []string{"null", value} {
				input[key] = json.RawMessage(raw)
				got, err := roundTrip[contract.AutoState](encode())
				if err != nil {
					t.Fatal(err)
				}
				var output map[string]json.RawMessage
				if err := json.Unmarshal([]byte(got), &output); err != nil {
					t.Fatal(err)
				}
				if string(output[key]) != raw {
					t.Fatalf("%s = %s, want %s", key, output[key], raw)
				}
			}
			delete(input, key)
			_, err := roundTrip[contract.AutoState](encode())
			checkPath(t, err, key)
		})
	}
	if got, err := roundTrip[contract.AutoState](`{"act":null}`); err != nil || got != `{"act":null}` {
		t.Fatalf("lineage reset = %s, %v", got, err)
	}
}

func TestStoredVoteHistory(t *testing.T) {
	for _, tc := range []struct{ name, reset, entries, path string }{
		{"out of order", "0", `[["low",2,2],["high",1,2]]`, "l[1][1]"},
		{"not folded", "0", `[["low",1,2],["high",2,1]]`, "l[1][2]"},
		{"at reset", "1", `[["low",1,2]]`, "l[0][1]"},
		{"duplicate sequence", "0", `[["low",1,2],["high",1,2]]`, "l[1][1]"},
		{"folded history", "1", `[["low",2,1],["high",3,2]]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := roundTrip[contract.Vote](`{"l":` + tc.entries + `,"reset_n":` + tc.reset + `,"t":0,"m":0,"dwell":0,"route":null,"from":0}`)
			if tc.path != "" {
				checkPath(t, err, tc.path)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPendingOptionalFields(t *testing.T) {
	for _, tc := range []struct{ field, path string }{
		{"", ""},
		{`,"auto_shadow":true`, ""},
		{`,"auto_recovery":true`, ""},
		{`,"auto_shadow":false`, "auto_shadow"},
		{`,"auto_recovery":false`, "auto_recovery"},
		{`,"auto_shadow":true,"auto_recovery":true`, "auto_recovery"},
		{`,"effort_beta":true,"effort_turn_before":0`, ""},
		{`,"effort_turn_before":1`, ""},
		{`,"effort_beta":false`, "effort_beta"},
		{`,"effort_turn_before":-1`, "effort_turn_before"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			_, err := roundTrip[contract.Pending](`{"m":"m","e":"none","d":"d","seq":3,"exp":0,"c":0,"tier":null` + tc.field + `}`)
			if tc.path != "" {
				checkPath(t, err, tc.path)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPendingVoteMatchesRating(t *testing.T) {
	rating := strings.Replace(strings.Replace(rate, `"n":0`, `"n":3`, 1), `"k":1`, `"k":2`, 1)
	for _, tc := range []struct{ name, n, k, path string }{
		{"both differ", "2", "1", "v.n"},
		{"cap differs", "3", "1", "v.k"},
		{"both match", "3", "2", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := roundTrip[contract.Pending](`{"m":"m","e":"none","d":"d","seq":3,"exp":0,"c":0,"tier":null,"r":` + rating + `,"v":{"n":` + tc.n + `,"add":"low","k":` + tc.k + `}}`)
			if tc.path != "" {
				checkPath(t, err, tc.path)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAutoHorizonDecode(t *testing.T) {
	const full = `{"demand":1,"headroom":false,"demandCause":"classifier","routedDemand":1,"seq":1,"mode":null,"cat":null,"cc":null,"ce":null,"act":null,"be":false,"fb":null,"ep":null,"obs":0,"tmp":null,"horizon":`
	for _, h := range []string{
		`{"count":0,"samples":{"verify":[1,3,5,1,4294967295]}}`,
		`{"active":"verify","count":4294967295,"samples":{}}`,
	} {
		s := full + h + `}`
		if got, err := roundTrip[contract.AutoState](s); err != nil || got != s {
			t.Fatalf("round trip %s: %s, %v", s, got, err)
		}
	}
	for _, h := range []string{
		`null`, `{"active":"uncertain","count":1,"samples":{}}`, `{"active":"verify","count":0,"samples":{}}`,
		`{"count":0,"samples":{}}`, `{"count":1,"samples":{"report":[2]}}`, `{"count":0,"samples":{"report":[0]}}`,
		`{"count":0,"samples":{"uncertain":[1]}}`, `{"count":0,"samples":{"x":[1]}}`, `{"count":0,"samples":{"produce":[4294967296]}}`,
		`{"active":"verify","count":1}`, `{"count":0,"samples":{"reason":[]}}`, `{"count":0,"samples":{"execute":[1,2,3,4,5,6]}}`,
	} {
		if _, err := roundTrip[contract.AutoState](full + h + `}`); err == nil {
			t.Errorf("accepted %s", h)
		}
	}
	if _, err := roundTrip[contract.AutoState](`{"act":null,"horizon":{"count":0,"samples":{"verify":[1]}}}`); err == nil {
		t.Fatal("partial Auto accepted history")
	}
}
