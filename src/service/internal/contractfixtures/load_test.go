package contractfixtures

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

type object = map[string]any

const wireURL = "https://fixtures.invalid/openapi.json"
const formatURL = "https://fixtures.invalid/fixture-format.json"

// Neither the OpenAPI document nor fixture schemas may resolve external resources.
type offline struct{}

func (offline) Load(url string) (any, error) {
	return nil, fmt.Errorf("unexpected schema reference %s", url)
}

func schemas(t *testing.T, root string) *jsonschema.Compiler {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(offline{})
	var spec object
	if err := yaml.Unmarshal(read(t, filepath.Join(root, "openapi.yaml")), &spec); err != nil {
		t.Fatal(err)
	}
	if err := c.AddResource(wireURL, spec); err != nil {
		t.Fatal(err)
	}
	if err := c.AddResource(formatURL, decode(t, read(t, filepath.Join(root, "fixture-format.json")))); err != nil {
		t.Fatal(err)
	}
	return c
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- The test harness supplies this fixture path.
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decode(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func validate(c *jsonschema.Compiler, location string, value any) error {
	s, err := c.Compile(location)
	if err != nil {
		return err
	}
	return s.Validate(value)
}

func wire(c *jsonschema.Compiler, component string, value any) error {
	return validate(c, wireURL+"#/components/schemas/"+component, value)
}

func responseError(c *jsonschema.Compiler, path string, status any, code any) error {
	n, ok := status.(float64)
	if !ok || n < 400 || n > 599 || n != float64(int(n)) {
		return errors.New("invalid HTTP error status")
	}
	loc := fmt.Sprintf("%s#/paths/%s/post/responses/%d/content/application~1json/schema", wireURL, strings.ReplaceAll(path, "/", "~1"), int(n))
	return validate(c, loc, object{"error": code})
}

func checkCase(c *jsonschema.Compiler, kind, path string, data any) error {
	if err := validate(c, formatURL+"#/$defs/"+kind, data); err != nil {
		return fmt.Errorf("fixture envelope: %w", err)
	}
	switch kind {
	case "route-reply":
		return checkReplyVectors(c, data)
	case "catalog":
		return checkCatalogPolicy(data.(object))
	case "auto-snapshot":
		return checkStateSnapshots(data)
	case "route":
		fixture := data.(object)
		given := fixture["given"].(object)
		if err := checkCatalog(c, path, given["catalog"]); err != nil {
			return err
		}
		raw := fixture["expect"].(object)
		if classifier, ok := given["classifier"].(object); ok {
			if err := checkRating(classifier["rating"].(object)); err != nil {
				return err
			}
		}
		if err := checkStateSnapshots(given["state"], given["commit_conflict"], raw["state_after"]); err != nil {
			return err
		}
		value, err := example(raw)
		if err != nil {
			return err
		}
		want := value.(object)
		if err := checkRouteInput(c, fixture["input"].(object), given, raw, want); err != nil {
			return err
		}
		if want["reject_check"] == float64(5) && given["reply_stub"] != true {
			return errors.New("guard 5 requires reply_stub: true")
		}
		if reply, ok := want["reply"].(object); ok {
			if status, ok := reply["status"]; ok {
				if given["reply_stub"] != true {
					return errors.New("route error requires reply_stub: true")
				}
				if len(reply) != 2 {
					return errors.New("route error requires only status and error")
				}
				if err := responseError(c, "/v1/route", status, reply["error"]); err != nil {
					return err
				}
			} else if want["reject_check"] == float64(5) {
				if err := checkInvalidPatch(c, reply); err != nil {
					return err
				}
			} else if err := wire(c, "RouteReply", reply); err != nil {
				return err
			}
		}
		if outcome, ok := want["outcome"]; ok {
			return wire(c, "Outcome", outcome)
		}
	case "http":
		fixture := data.(object)
		want := fixture["expect"].(object)
		request := fixture["request"].(object)
		path := request["path"].(string)
		if n, ok := request["body_size"].(float64); ok && n <= httpBodyLimit(path) {
			return errors.New("body_size must exceed the endpoint limit")
		}
		success := httpSuccessStatus(path)
		if code := want["error"]; code != nil {
			if err := responseError(c, path, want["status"], code); err != nil {
				return err
			}
		} else if want["status"] != float64(success) {
			return errors.New("unexpected HTTP success status")
		}
		if fixture["status"] == "draft" {
			if raw, ok := request["body"].(string); ok {
				var parsed any
				if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
					return err
				}
				return wire(c, httpComponents[path], parsed)
			}
			return nil
		}
		status, code := httpReference(c, fixture)
		if want["status"] != float64(status) || want["error"] != code {
			return fmt.Errorf("HTTP reference: got %d %v", status, code)
		}

	default:
		for _, entry := range data.([]any) {
			raw := entry.(object)["expect"]
			want, err := example(raw)
			if err != nil {
				return err
			}
			if kind == "projection" && raw != nil {
				if _, ok := raw.(object); !ok {
					return errors.New("projection expectation must be an object or literal null")
				}
				if err := wire(c, "Projection", want); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func checkRouteInput(c *jsonschema.Compiler, input, given, raw, want object) error {
	body := input["body"].(object)
	model, ok := body["model"].(string)
	if !ok || input["requested_model"] != model {
		return errors.New("input.requested_model does not match input.body.model")
	}
	headers, identity := input["headers"].(object), input["identity"].(object)
	child, ok := headers["X-Claude-Code-Agent-Id"]
	if !ok {
		child = "main"
	}
	if identity["session"] != headers["X-Claude-Code-Session-Id"] || identity["child"] != child {
		return errors.New("input.identity session or child does not match input.headers")
	}
	callType, ok := input["call_type"].(string)
	if !ok {
		callType = "anthropic_messages"
	}
	adapter, _ := given["adapter"].(object)
	routed := callType == "anthropic_messages" && routedAlias(model, adapter) && validGroup(identity, adapter)
	if routed != (raw["projection"] != nil) {
		return errors.New("expect.projection does not match input routing eligibility")
	}
	if !routed {
		if raw["reply"] != nil || raw["applied"] != "unchanged" {
			return errors.New("null projection requires a null reply and unchanged apply")
		}
		return nil
	}
	if err := wire(c, "RouteRequest", want["projection"]); err != nil {
		return err
	}
	projected := raw["projection"].(object)
	for _, field := range []string{"requested_model", "allowed_models"} {
		if !match(projected[field], input[field]) {
			return fmt.Errorf("projection.%s does not match input", field)
		}
	}
	resolved := make(object, len(identity))
	for key, value := range identity {
		resolved[key] = value
	}
	if identity["group"] == nil {
		def, _ := adapter["default_group"].(string)
		resolved["group"] = def
	}
	if !match(projected["identity"], resolved) {
		return errors.New("projection.identity does not match input")
	}
	if !match(withoutToolAct(projected["request"]), projection(body)) {
		return errors.New("projection.request does not match input.body")
	}
	return nil
}

// routedAlias reports whether the adapter acts on a model under the fixture's adapter config.
func routedAlias(model string, adapter object) bool {
	if aliases, ok := adapter["routed_aliases"].([]any); ok {
		for _, alias := range aliases {
			if alias == model {
				return true
			}
		}
		return false
	}
	return strings.HasPrefix(model, "router/")
}

// validGroup checks the input team or the optional scope default for a teamless request.
func validGroup(identity, adapter object) bool {
	value := identity["group"]
	if value == nil {
		value = adapter["default_group"]
		if value == nil {
			return true
		}
	}
	group, ok := value.(string)
	return ok && group != "" && len(group) <= 256 && utf8.ValidString(group) && !strings.ContainsRune(group, 0x1F)
}

func checkCatalog(c *jsonschema.Compiler, casePath string, catalog any) error {
	if name, ok := catalog.(string); ok {
		if filepath.IsAbs(name) || filepath.Ext(name) != ".json" {
			return errors.New("catalog must be a relative JSON path")
		}
		dir := filepath.Dir(casePath)
		path, err := filepath.EvalSymlinks(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("catalog: %w", err)
		}
		root, err := filepath.EvalSymlinks(filepath.Dir(dir))
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsLocal(rel) {
			return errors.New("catalog must be inside fixtures")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("catalog: %w", err)
		}
		if err := json.Unmarshal(data, &catalog); err != nil {
			return fmt.Errorf("catalog: %w", err)
		}
	}
	if err := validate(c, formatURL+"#/$defs/catalog", catalog); err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	return checkCatalogPolicy(catalog.(object))
}

func checkInvalidPatch(c *jsonschema.Compiler, reply object) error {
	if err := wire(c, "RouteReply", reply); err == nil {
		return errors.New("guard 5 reply must violate the patch allowlist")
	}
	if ops, ok := reply["patch"].([]any); ok {
		for _, op := range ops {
			if patch, ok := op.(object); ok && patch["path"] == "/temperature" {
				// Validate the remaining reply and op fields, not just that some error occurred.
				patch["path"] = "/thinking"
				defer func() { patch["path"] = "/temperature" }()
				return wire(c, "RouteReply", reply)
			}
		}
	}
	return errors.New("guard 5 fixture lacks the denied patch path")
}

func TestLoadFixtures(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api")
	c := schemas(t, root)
	fixtures := filepath.Join(root, "fixtures")
	seen := map[string]bool{}
	err := filepath.WalkDir(fixtures, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || path == filepath.Join(fixtures, "README.md") {
			return nil
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".json" {
			return fmt.Errorf("unexpected fixture file %s", path)
		}
		rel, err := filepath.Rel(fixtures, path)
		if err != nil {
			return err
		}
		seen[filepath.ToSlash(rel)] = true
		kind, name := fixtureKind(path), strings.TrimSuffix(entry.Name(), ".json")
		t.Run(kind+"/"+name, func(t *testing.T) {
			data := decode(t, read(t, path))
			if err := checkCase(c, kind, path, data); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "fingerprint", "scope", "projection", "receipt", "patch":
				for _, row := range data.([]any) {
					if kind == "patch" {
						r := row.(object)
						if (wire(c, "Patch", r["input"]) == nil) != r["expect"] {
							t.Errorf("patch vector %v mismatch", r["name"])
						}
					} else {
						checkVector(t, kind, row.(object))
					}
				}
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	format := decode(t, read(t, filepath.Join(root, "fixture-format.json"))).(object)
	required := format["x-required-fixtures"].([]any)
	errorCodes, err := c.Compile(wireURL + "#/components/schemas/Error/properties/error")
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range errorCodes.Enum.Values {
		required = append(required, fmt.Sprintf("route/route-%s.json", code))
	}
	for _, path := range required {
		if !seen[path.(string)] {
			t.Errorf("missing fixture %s", path)
		}
	}
}

func fixtureKind(path string) string {
	dir := filepath.Base(filepath.Dir(path))
	if dir == "fixtures" || dir == "vectors" {
		return strings.TrimSuffix(filepath.Base(path), ".json")
	}
	return dir
}

func TestInvalidFixture(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api")
	c := schemas(t, root)
	toolUse := func(f object) object {
		request := f["expect"].(object)["projection"].(object)["request"].(object)
		return request["messages"].([]any)[1].(object)["content"].([]any)[0].(object)
	}
	for _, tc := range []struct {
		name      string
		fixture   string
		mutate    func(object)
		errorText string
	}{
		{"wire schema", "route/new-ask.json", func(f object) { f["expect"].(object)["projection"].(object)["protocol"] = "other" }, "protocol"},
		{"required key", "route/new-ask.json", func(f object) { delete(f, "given") }, "fixture envelope"},
		{"empty reply corpus", "vectors/route-reply.json", func(f object) { f["cases"] = []any{} }, "fixture envelope"},
		{"unknown matcher", "route/new-ask.json", func(f object) { f["expect"].(object)["projection"].(object)["attempt_id"] = "<uuid8>" }, "unknown matcher"},
		{"missing reply stub", "route/new-ask.json", func(f object) { f["expect"].(object)["reply"] = object{"status": float64(503), "error": "unavailable"} }, "reply_stub"},
		{"projection body mismatch", "route/new-ask.json", func(f object) { f["input"].(object)["body"].(object)["max_tokens"] = float64(15) }, "projection.request"},
		{"projection identity mismatch", "route/new-ask.json", func(f object) { f["expect"].(object)["projection"].(object)["identity"].(object)["session"] = "other" }, "projection.identity"},
		{"missing catalog", "route/new-ask.json", func(f object) { f["given"].(object)["catalog"] = "../absent.json" }, "catalog:"},
		{"invalid inline catalog", "route/new-ask.json", func(f object) { f["given"].(object)["catalog"] = object{} }, "catalog:"},
		{"routed without projection", "route/new-ask.json", func(f object) { f["expect"].(object)["projection"] = nil }, "routing eligibility"},
		{"wrong call type", "route/new-ask.json", func(f object) { f["input"].(object)["call_type"] = "completion" }, "routing eligibility"},
		{"bypass has reply", "route/non-messages.json", func(f object) { f["expect"].(object)["reply"] = object{} }, "null reply"},
		{"bypass applies edits", "route/non-router-model.json", func(f object) { f["expect"].(object)["applied"] = object{} }, "unchanged apply"},
		{"guard 5 without stub", "route/guard-5.json", func(f object) { delete(f["given"].(object), "reply_stub") }, "guard 5 requires reply_stub"},
		{"projected digest matcher", "route/unknown-provenance.json", func(f object) {
			request := f["expect"].(object)["projection"].(object)["request"].(object)
			block := request["messages"].([]any)[1].(object)["content"].([]any)[0].(object)
			block["signature_sha256"] = "<sha256>"
		}, ""},
		{"wrong request name", "route/new-ask.json", func(f object) { f["input"].(object)["body"].(object)["model"] = "router/other" }, "input.body.model"},
		{"wrong session header", "route/new-ask.json", func(f object) { delete(f["input"].(object)["headers"].(object), "X-Claude-Code-Session-Id") }, "input.headers"},
		{"wrong child header", "route/new-ask.json", func(f object) { f["input"].(object)["headers"].(object)["X-Claude-Code-Agent-Id"] = "other" }, "input.headers"},
		{"short reply receipt", "route/new-ask.json", func(f object) { f["expect"].(object)["reply"].(object)["receipt"] = "a_b-c" }, "receipt"},
		{"missing version", "http/missing-version.json", func(f object) { f["expect"] = object{"status": float64(200), "error": nil} }, "HTTP reference"},
		{"stateless route with Redis down", "http/redis-down-no-session.json", func(f object) { f["expect"] = object{"status": float64(503), "error": "unavailable"} }, "HTTP reference"},
		{"stateless event with Redis down", "http/stateless-attempt-redis-down.json", func(f object) { f["expect"] = object{"status": float64(503), "error": "unavailable"} }, "HTTP reference"},
		{"draft attempt missing fields", "http/attempt.json", func(f object) {
			f["status"], f["blocked_by"] = "draft", "test unresolved outcome"
			f["request"].(object)["body"] = "{}"
		}, "missing properties"},
		{"route size at limit", "http/route-too-large.json", func(f object) { f["request"].(object)["body_size"] = float64(8 << 20) }, "body_size"},
		{"outcome size at limit", "http/outcome-too-large.json", func(f object) { f["request"].(object)["body_size"] = float64(64 << 10) }, "body_size"},
		{"oversize with success", "http/route-too-large.json", func(f object) { f["expect"] = object{"status": float64(200), "error": nil} }, "HTTP reference"},
		{"missing tool act", "route/continuation.json", func(f object) { delete(toolUse(f), "act") }, "act"},
		{"unknown tool act", "route/continuation.json", func(f object) { toolUse(f)["act"] = "write" }, "/act"},
		{"raw tool arguments", "route/continuation.json", func(f object) { toolUse(f)["input"] = object{"file_path": "docs/guide.md"} }, "input"},
		{"unknown reply reason", "route/new-ask.json", func(f object) { f["expect"].(object)["reply"].(object)["reason"] = "unknown_reason" }, "/reason"},
		{"tmp_refit reply reason", "route/new-ask.json", func(f object) { f["expect"].(object)["reply"].(object)["reason"] = "tmp_refit" }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(root, "fixtures", tc.fixture)
			data := decode(t, read(t, path)).(object)
			tc.mutate(data)
			err := checkCase(c, fixtureKind(path), path, data)
			if tc.errorText == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.errorText) {
				t.Fatalf("wanted %s, got %v", tc.errorText, err)
			}
		})
	}
}

var httpComponents = map[string]string{"/v1/route": "RouteRequest", "/v1/outcome": "Outcome", "/v1/attempt": "Attempt"}

func httpBodyLimit(path string) float64 {
	if path == "/v1/route" {
		return 8 << 20
	}
	return 64 << 10
}

func httpSuccessStatus(path string) int {
	if path == "/v1/route" {
		return 200
	}
	return 204
}

func httpReference(c *jsonschema.Compiler, fixture object) (int, any) {
	request := fixture["request"].(object)
	headers := request["headers"].(object)
	path := request["path"].(string)
	body, _ := request["body"].(string)
	size := float64(len(body))
	if n, ok := request["body_size"].(float64); ok {
		size = n
	}
	if size > httpBodyLimit(path) {
		return 413, "too_large"
	}
	if headers["x-router-contract"] != "2" {
		return 409, "contract_version"
	}
	ts, _ := headers["x-router-ts"].(string)
	timestamp, err := strconv.ParseInt(ts, 10, 64)
	now, _ := fixture["now_ms"].(float64)
	sigText, _ := headers["x-router-sig"].(string)
	sig, sigErr := hex.DecodeString(sigText)
	message := []byte(ts + "\n" + request["method"].(string) + "\n" + path + "\n" + body)
	key, _ := fixture["key"].(string)
	previous, hasPrevious := fixture["previous_key"].(string)
	if err != nil || timestamp < int64(now)-30000 || timestamp > int64(now)+30000 || sigErr != nil || len(sig) != 32 || (!validMAC(key, message, sig) && (!hasPrevious || !validMAC(previous, message, sig))) || fixture["replay"] == true {
		return 401, "bad_signature"
	}
	var parsed any
	if json.Unmarshal([]byte(body), &parsed) != nil {
		return 400, "invalid_request"
	}
	if wire(c, httpComponents[path], parsed) != nil {
		return 400, "invalid_request"
	}
	obj := parsed.(object)
	var stateless bool
	if path == "/v1/route" {
		// The schema checks the value, not the spelling or int64 range.
		var route struct {
			Request struct {
				MaxTokens     int64  `json:"max_tokens"`
				ToolUseChars  uint64 `json:"tool_use_chars"`
				ThinkingChars uint64 `json:"thinking_chars"`
			} `json:"request"`
		}
		if json.Unmarshal([]byte(body), &route) != nil {
			return 400, "invalid_request"
		}
		stateless = obj["identity"].(object)["session"] == nil
	} else {
		decoded, ok := receipt(object{"receipt": obj["receipt"], "current_key": key, "previous_key": fixture["previous_key"]}).(object)
		if !ok {
			return 401, "bad_signature"
		}
		stateless = decoded["scope_hash"] == strings.Repeat("0", 64) && decoded["seq"] == "0"
	}
	if fixture["redis"] == "down" && !stateless {
		return 503, "unavailable"
	}
	return httpSuccessStatus(path), nil
}

func TestProjectionExpectationRequiresObjectOrLiteralNull(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api")
	path := filepath.Join(root, "fixtures", "vectors", "projection.json")
	row := decode(t, read(t, path)).([]any)[0].(object)
	row["expect"] = "<any>"
	err := checkCase(schemas(t, root), "projection", path, []any{row})
	if err == nil || !strings.Contains(err.Error(), "projection expectation must be an object") {
		t.Fatalf("expected projection shape rejection, got %v", err)
	}
}
