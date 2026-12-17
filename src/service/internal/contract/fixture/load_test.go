package fixture

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

const specURL = "https://fixtures.invalid/openapi.json"
const formatURL = "https://fixtures.invalid/fixture-format.json"

type offline struct{}

func (offline) Load(url string) (any, error) {
	return nil, fmt.Errorf("unexpected external schema reference: %s", url)
}

type object = map[string]any

func read(t *testing.T, path string) json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- The test harness supplies this fixture path.
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func parse(t *testing.T, v any) any {
	t.Helper()
	got, err := parsed(v)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
func marshal(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func fixtureRoot(t *testing.T) string {
	t.Helper()
	root, err := Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return root
}
func schemas(t *testing.T, root string) *jsonschema.Compiler {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(offline{})
	var wire object
	if err := yaml.Unmarshal(read(t, filepath.Join(root, "openapi.yaml")), &wire); err != nil {
		t.Fatal(err)
	}
	if err := c.AddResource(specURL, wire); err != nil {
		t.Fatal(err)
	}
	if err := c.AddResource(formatURL, parse(t, read(t, filepath.Join(root, "fixture-format.json")))); err != nil {
		t.Fatal(err)
	}
	return c
}
func schema(t *testing.T, c *jsonschema.Compiler, location string) *jsonschema.Schema {
	t.Helper()
	s, err := c.Compile(location)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLoadReplyVectorsChecksMatchers(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("api/fixtures/vectors", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("api/openapi.yaml", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const path = "vectors/route-reply.json"
	for _, tc := range []struct{ name, base, mutation string }{
		{"valid", "<uuid7>", "<uuid7>"},
		{"unknown base matcher", "<uuid8>", "<uuid7>"},
		{"unknown mutation matcher", "<uuid7>", "<uuid8>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"base":{"decision_id":%q},"cases":[{"name":"case","changes":{"decision_id":%q},"reject_check":null}]}`, tc.base, tc.mutation)
			if err := os.WriteFile("api/fixtures/"+path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := LoadAs[RouteReplyVectors](t.Context(), path)
			if tc.name == "valid" {
				if err != nil || len(got.Cases) != 1 || got.Cases[0].Name != "case" {
					t.Fatalf("loaded cases = %+v, error = %v; want one case named case", got.Cases, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "unknown matcher <uuid8>") {
				t.Fatalf("wanted unknown matcher error, got %v", err)
			}
		})
	}
}

func TestFixtureRoundTrip(t *testing.T) {
	root := fixtureRoot(t)
	dir := filepath.Join(root, "fixtures")
	count := 0
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		count++
		t.Run(rel, func(t *testing.T) {
			value, err := Load(t.Context(), rel)
			if err != nil {
				t.Fatal(err)
			}
			if err := compare(read(t, path), value, false); err != nil {
				t.Fatal(err)
			}
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var format struct {
		Required []string `json:"x-required-fixtures"`
	}
	if err := json.Unmarshal(read(t, filepath.Join(root, "fixture-format.json")), &format); err != nil {
		t.Fatal(err)
	}
	if count == 0 || count < len(format.Required) {
		t.Fatalf("loaded %d of at least %d fixtures", count, len(format.Required))
	}
	t.Logf("round-tripped %d JSON files", count)
}

func samples(s string) any {
	switch s {
	case "<uuid7>":
		return "018bcfe5-6800-7000-8000-000000000000"
	case "<receipt>":
		return "AQABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4fAYvP5WgAcACAAAAAAAAAAAGLz-VoAHAAgAAAAAAAAAP-3LqYdlQyEAt0ZW5hbnQtdGVzdMrxnmylJrq5RlkAjJsjbEw"
	case "<sha256>":
		return strings.Repeat("a", 64)
	case "<ts>":
		return json.Number("1700000000000")
	default:
		return nil
	}
}

func decodeWire[T interface{ Validate() error }](data []byte) error {
	v, err := contract.Decode[T](data)
	if err != nil {
		return err
	}
	return v.Validate()
}

type decoder func([]byte) error

func wireAgreement(t *testing.T, c *jsonschema.Compiler, component string, data any, decode decoder) error {
	t.Helper()
	want := schema(t, c, specURL+"#/components/schemas/"+component).Validate(data)
	got := decode(marshal(t, data))
	if (want == nil) != (got == nil) {
		t.Fatalf("%s: schema error = %v; Go error = %v", component, want, got)
	}
	if got != nil {
		requirePath(t, got, "")
	}
	return got
}

func requirePath(t *testing.T, err error, path string) {
	t.Helper()
	var typed *contract.ValidationError
	if !errors.Is(err, contract.ErrInvalidRequest) || !errors.As(err, &typed) {
		t.Fatalf("expected validation error, got %v", err)
	}
	if typed.Path == "" || path != "" && typed.Path != path {
		t.Fatalf("path = %q, want %q", typed.Path, path)
	}
}

func TestFixtureWireAgreement(t *testing.T) {
	root := fixtureRoot(t)
	c := schemas(t, root)
	for _, kind := range []string{"route", "http"} {
		paths, err := filepath.Glob(filepath.Join(root, "fixtures", kind, "*.json"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("%s: no fixtures (%v)", kind, err)
		}
		for _, path := range paths {
			t.Run(kind+"/"+filepath.Base(path), func(t *testing.T) {
				raw := parse(t, read(t, path)).(object)
				if kind == "http" {
					checkHTTP(t, c, raw)
					return
				}
				checkRoute(t, c, raw)
			})
		}
	}
	for _, test := range []struct {
		file, component, field string
		decode                 decoder
	}{
		{"projection", "Projection", "expect", decodeWire[contract.Projection]},
		{"patch", "Patch", "input", decodeWire[contract.Patch]},
	} {
		rows := parse(t, read(t, filepath.Join(root, "fixtures", "vectors", test.file+".json"))).([]any)
		for _, item := range rows {
			row := item.(object)
			if row[test.field] == nil {
				continue
			}
			t.Run(test.file+"/"+row["name"].(string), func(t *testing.T) {
				got := wireAgreement(t, c, test.component, row[test.field], test.decode)
				if test.file == "patch" && (got == nil) != row["expect"].(bool) {
					t.Fatalf("patch verdict: %v", got)
				}
			})
		}
	}
	_ = wireAgreement(t, c, "Catalog", parse(t, read(t, filepath.Join(root, "fixtures", "catalog.json"))), decodeWire[contract.Catalog]) // The helper checks agreement; this case does not assert a specific error path.
	checkSnapshot(t, c, parse(t, read(t, filepath.Join(root, "fixtures", "auto-snapshot.json"))))
}

func checkSnapshot(t *testing.T, c *jsonschema.Compiler, value any) {
	t.Helper()
	if value == nil {
		return
	}
	if err := schema(t, c, formatURL+"#/$defs/scopeSnapshot").Validate(value); err != nil {
		t.Fatal(err)
	}
	if err := decodeWire[contract.ScopeSnapshot](marshal(t, value)); err != nil {
		t.Fatal(err)
	}
}

func checkRoute(t *testing.T, c *jsonschema.Compiler, row object) {
	t.Helper()
	given := row["given"].(object)
	if config, ok := given["catalog"].(object); ok {
		_ = wireAgreement(t, c, "Catalog", config, decodeWire[contract.Catalog]) // The helper checks agreement; this case does not assert a specific error path.
	}
	if classifier, ok := given["classifier"].(object); ok {
		_ = wireAgreement(t, c, "ClassifierRating", classifier["rating"], decodeWire[contract.ClassifierRating]) // The helper checks agreement; this case does not assert a specific error path.
	}
	want := row["expect"].(object)
	for _, state := range []any{given["state"], given["commit_conflict"], want["state_after"]} {
		checkSnapshot(t, c, state)
	}
	if err := walkMatchers(want, "$", samples); err != nil {
		t.Fatal(err)
	}
	if request := want["projection"]; request != nil {
		_ = wireAgreement(t, c, "RouteRequest", request, decodeWire[contract.RouteRequest]) // The helper checks agreement; this case does not assert a specific error path.
	}
	if reply, ok := want["reply"].(object); ok {
		if _, httpError := reply["status"]; httpError {
			_ = wireAgreement(t, c, "Error", object{"error": reply["error"]}, decodeWire[contract.Error]) // The helper checks agreement; this case does not assert a specific error path.
		} else {
			got := wireAgreement(t, c, "RouteReply", reply, decodeWire[contract.RouteReply])
			if want["reject_check"] == json.Number("5") {
				requirePath(t, got, "patch[2].path")
			} else if got != nil {
				t.Fatal(got)
			}
		}
	}
	if outcome := want["outcome"]; outcome != nil {
		_ = wireAgreement(t, c, "Outcome", outcome, decodeWire[contract.Outcome]) // The helper checks agreement; this case does not assert a specific error path.
	}
}

func checkHTTP(t *testing.T, c *jsonschema.Compiler, row object) {
	t.Helper()
	want := row["expect"].(object)
	if code := want["error"]; code != nil {
		_ = wireAgreement(t, c, "Error", object{"error": code}, decodeWire[contract.Error]) // The helper checks agreement; this case does not assert a specific error path.
	}
	r := row["request"].(object)
	if text, ok := r["body"].(string); ok {
		body := json.RawMessage(text)
		if !json.Valid(body) {
			requirePath(t, parseHTTPError(t, row), "$")
			return
		}
		value := parse(t, body)
		switch r["path"] {
		case "/v1/route":
			decimalPath := map[string]string{
				"route-decimal-max-tokens":     "request.max_tokens",
				"route-decimal-tool-use-chars": "request.tool_use_chars",
			}[row["name"].(string)]
			if decimalPath != "" {
				// JSON Schema accepts mathematically integral decimals; §5 checks the literal.
				if err := schema(t, c, specURL+"#/components/schemas/RouteRequest").Validate(value); err != nil {
					t.Fatal(err)
				}
				requirePath(t, parseHTTPError(t, row), decimalPath)
				return
			}
			_ = wireAgreement(t, c, "RouteRequest", value, decodeWire[contract.RouteRequest]) // The helper checks agreement; this case does not assert a specific error path.
			if row["name"] == "route-invalid-alias-name" {
				requirePath(t, parseHTTPError(t, row), "requested_model")
			}
		case "/v1/outcome":
			_ = wireAgreement(t, c, "Outcome", value, decodeWire[contract.Outcome]) // The helper checks agreement; this case does not assert a specific error path.
		case "/v1/attempt":
			_ = wireAgreement(t, c, "Attempt", value, decodeWire[contract.Attempt]) // The helper checks agreement; this case does not assert a specific error path.
		default:
			t.Fatalf("unexpected path %v", r["path"])
		}
	}
}

func parseHTTPError(t *testing.T, row object) error {
	t.Helper()
	var hc HTTPCase
	if err := json.Unmarshal(marshal(t, row), &hc); err != nil {
		t.Fatal(err)
	}
	_, err := hc.Request.DecodeBody()
	return err
}

func TestWireMutations(t *testing.T) {
	c := schemas(t, fixtureRoot(t))
	models := []struct {
		component, valid string
		decode           decoder
	}{
		{"RouteRequest", `{"attempt_id":"018bcfe5-6800-7000-8000-000000000000","call_id":null,"protocol":"anthropic-messages","requested_model":"router/auto","identity":{"tenant":"","group":"","principal":"","session":null,"child":""},"allowed_models":[],"request":{"messages":[{"role":"user","content":[{"type":"text","text":""}]}],"max_tokens":0}}`, decodeWire[contract.RouteRequest]},
		{"RouteReply", fmt.Sprintf(`{"decision_id":"018bcfe5-6800-7000-8000-000000000000","model":null,"patch":[],"history":[],"fallbacks":[],"receipt":%q,"reason":"pinned"}`, "AQABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4fAYvP5WgAcACAAAAAAAAAAAGLz-VoAHAAgAAAAAAAAAP-3LqYdlQyEAt0ZW5hbnQtdGVzdMrxnmylJrq5RlkAjJsjbEw"), decodeWire[contract.RouteReply]},
		{"Outcome", `{"receipt":"","kind":"success","served":null,"status":null,"error_class":null,"usage":null,"ttft_ms":null,"output_fingerprint":null,"reject_check":null}`, decodeWire[contract.Outcome]},
		{"Attempt", `{"receipt":"","model_group":"","model_id":"","fallback_depth":null,"status":null,"error_class":null}`, decodeWire[contract.Attempt]},
		{"ClassifierRating", `{"tier":"medium","act":"code","conf":1,"p":{"micro":0,"low":0,"medium":1,"high":0,"uncertain":0}}`, decodeWire[contract.ClassifierRating]},
	}
	for _, model := range models {
		good := parse(t, json.RawMessage(model.valid)).(object)
		if err := wireAgreement(t, c, model.component, good, model.decode); err != nil {
			t.Fatal(err)
		}
		for key := range good {
			t.Run(model.component+"/drop-"+key, func(t *testing.T) {
				candidate := parse(t, json.RawMessage(model.valid)).(object)
				delete(candidate, key)
				requirePath(t, wireAgreement(t, c, model.component, candidate, model.decode), key)
			})
		}
	}
	for _, tc := range []struct {
		name, component, source, key, with, path string
		decode                                   decoder
	}{
		{"unknown-key", "RouteRequest", models[0].valid, "extra", "true", "extra", models[0].decode},
		{"bad-protocol", "RouteRequest", models[0].valid, "protocol", `"other"`, "protocol", models[0].decode},
		{"non-uuid", "RouteRequest", models[0].valid, "attempt_id", `"nope"`, "attempt_id", models[0].decode},
		{"nested-null", "RouteRequest", models[0].valid, "request", `{"max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":null}]}]}`, "request.messages[0].content[0].text", models[0].decode},
		{"raw-tool-input", "Block", `{"type":"tool_use","id":"demo","name":"Check","act":"read"}`, "input", `{}`, "input", decodeWire[contract.Block]},
		{"raw-thinking", "Block", `{"type":"thinking","signature_sha256":"` + strings.Repeat("a", 64) + `"}`, "thinking", `"synthetic"`, "thinking", decodeWire[contract.Block]},
		{"invalid-history", "RouteReply", models[1].valid, "history", `[{"op":"strip_keyword","ordinal":0}]`, "history[0].keyword", models[1].decode},
		{"fallbacks-bounded", "RouteReply", models[1].valid, "fallbacks", `[{"model":"m"},{"model":"n"}]`, "fallbacks", models[1].decode},
		{"bad-output-digest", "Outcome", models[2].valid, "output_fingerprint", `"short"`, "output_fingerprint", models[2].decode},
		{"reject-check-upper-bound", "Outcome", models[2].valid, "reject_check", "8", "reject_check", models[2].decode},
		{"reject-check-lower-bound", "Outcome", models[2].valid, "reject_check", "0", "reject_check", models[2].decode},
		{"attempt-depth", "Attempt", models[3].valid, "fallback_depth", "2", "fallback_depth", models[3].decode},
		{"probability-range", "ClassifierRating", models[4].valid, "conf", "1.5", "conf", models[4].decode},
		{"bad-activity", "ClassifierRating", models[4].valid, "act", `"other"`, "act", models[4].decode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := parse(t, json.RawMessage(tc.source)).(object)
			candidate[tc.key] = parse(t, json.RawMessage(tc.with))
			requirePath(t, wireAgreement(t, c, tc.component, candidate, tc.decode), tc.path)
		})
	}
	t.Run("probability-sum-normative-rule", func(t *testing.T) {
		candidate := parse(t, json.RawMessage(models[4].valid)).(object)
		candidate["p"].(object)["medium"] = json.Number("0.9")
		if err := schema(t, c, specURL+"#/components/schemas/ClassifierRating").Validate(candidate); err != nil {
			t.Fatalf("OpenAPI describes the sum but does not constrain it: %v", err)
		}
		requirePath(t, models[4].decode(marshal(t, candidate)), "p")
	})
}
