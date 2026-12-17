package contractfixtures

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func enumConstants(t *testing.T) map[string][]string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join("..", "contract", "enums.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	cfg := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	pkg, err := cfg.Check("contract", fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string][]string)
	for _, name := range pkg.Scope().Names() {
		c, ok := pkg.Scope().Lookup(name).(*types.Const)
		if !ok || c.Val().Kind() != constant.String {
			continue
		}
		if typ, ok := c.Type().(*types.Named); ok {
			name := typ.Obj().Name()
			out[name] = append(out[name], constant.StringVal(c.Val()))
		}
	}
	return out
}

func TestOpenAPIWireConstants(t *testing.T) {
	c := schemas(t, filepath.Join("..", "..", "..", "..", "api"))
	goEnums := enumConstants(t)
	for _, tc := range []struct {
		typeName string
		paths    string // Union of schema branches, separated by spaces.
	}{
		{"Tier", "ClassifierRating/properties/tier"},
		{"Activity", "ClassifierActivity"},
		{"PhaseChoice", "ClassifierRating/properties/phase/anyOf/0/properties/choice"},
		{"Effort", "CatalogEffort"},
		{"Protocol", "RouteRequest/properties/protocol"},
		{"OutcomeKind", "Outcome/properties/kind"},
		{"PatchOp", "Patch/oneOf/0/properties/op Patch/oneOf/1/properties/op"},
		{"PatchPath", "Patch/oneOf/0/properties/path"},
		{"PatchPath", "Patch/oneOf/1/properties/path"},
		{"HistoryOp", "History/oneOf/0/properties/op History/oneOf/1/properties/op"},
		{"Reason", "RouteReply/properties/reason"},
		{"ErrorCode", "Error/properties/error"},
		{"RolloutState", "Catalog/properties/rollout/properties/state"},
		{"RolloutEngine", "Catalog/properties/rollout/properties/engine"},
		{"RoutingEngine", "Catalog/properties/routingEngine"},
		{"Mode", "Catalog/properties/mode"},
		{"ActivityRouting", "Catalog/properties/activityRouting"},
		{"BlockType", "Block/oneOf/0/properties/type Block/oneOf/1/properties/type Block/oneOf/2/properties/type Block/oneOf/3/properties/type Block/oneOf/4/properties/type"},
		{"ToolActivity", "Block/oneOf/2/properties/act"},
	} {
		t.Run(tc.typeName, func(t *testing.T) {
			var want []string
			for path := range strings.FieldsSeq(tc.paths) {
				s, err := c.Compile(wireURL + "#/components/schemas/" + path)
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case s.Const != nil:
					want = append(want, (*s.Const).(string))
				case s.Enum != nil:
					for _, v := range s.Enum.Values {
						want = append(want, v.(string))
					}
				default:
					t.Fatalf("%s has neither const nor enum", path)
				}
			}
			got := goEnums[tc.typeName]
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("Go %v differs from OpenAPI %v (%s)", got, want, tc.paths)
			}
		})
	}
	version, err := c.Compile(wireURL + "#/components/parameters/x-router-contract/schema")
	if err != nil {
		t.Fatal(err)
	}
	if version.Const == nil || *version.Const != contract.WireVersion {
		t.Errorf("wire version %q does not match the OpenAPI header const", contract.WireVersion)
	}
}

func TestOpenAPIProjectionTextLimits(t *testing.T) {
	c := schemas(t, filepath.Join("..", "..", "..", "..", "api"))
	for _, tc := range []struct {
		name, path string
		projection func(string) contract.Projection
	}{
		{"system", "Projection/properties/system/items/properties/text", func(text string) contract.Projection {
			return contract.Projection{Messages: []contract.Message{}, System: []contract.SystemBlock{{Type: contract.BlockText, Text: text}}}
		}},
		{"tool_result", "Block/oneOf/3/properties/text", func(text string) contract.Projection {
			return contract.Projection{Messages: []contract.Message{{Role: "user", Content: []contract.Block{{
				Type: contract.BlockToolResult, Text: &text, ToolUseID: new("test-tool"), IsError: new(false),
			}}}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := c.Compile(wireURL + "#/components/schemas/" + tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if s.MaxLength == nil {
				t.Fatal("schema has no text limit")
			}
			text := strings.Repeat("é", *s.MaxLength)
			if err := tc.projection(text).Validate(); err != nil {
				t.Errorf("Go rejected the OpenAPI limit (%d Unicode code points): %v", *s.MaxLength, err)
			}
			if err := tc.projection(text + "é").Validate(); err == nil {
				t.Error("Go accepted one code point past the OpenAPI limit")
			}
		})
	}
}

func checkReplyVectors(c *jsonschema.Compiler, data any) error {
	envelope := data.(object) // The shared fixture schema has already checked the shape.
	base := envelope["base"].(object)
	cases := envelope["cases"].([]any)
	check := func(reply object, valid bool) error {
		v, err := example(reply)
		if err != nil {
			return err
		}
		expect := func(layer string, err error) error {
			switch {
			case valid && err != nil:
				return fmt.Errorf("%s rejected the valid reply: %w", layer, err)
			case !valid && err == nil:
				return fmt.Errorf("%s accepted the invalid reply", layer)
			default:
				return nil
			}
		}
		if err := expect("OpenAPI", wire(c, "RouteReply", v)); err != nil {
			return err
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = contract.Decode[contract.RouteReply](raw)
		return expect("Go decoder", err)
	}
	if err := check(base, true); err != nil {
		return fmt.Errorf("base reply: %w", err)
	}
	seen := make(map[string]bool, len(cases))
	for _, item := range cases {
		row := item.(object)
		name := row["name"].(string)
		changes := row["changes"].(object)
		if seen[name] {
			return fmt.Errorf("duplicate reply vector %q", name)
		}
		seen[name] = true
		reply := maps.Clone(base)
		for field, value := range changes {
			if _, ok := base[field]; !ok {
				return fmt.Errorf("reply vector %q: unknown field %q", name, field)
			}
			reply[field] = value
		}
		if err := check(reply, false); err != nil {
			return fmt.Errorf("reply vector %q: %w", name, err)
		}
	}
	return nil
}
