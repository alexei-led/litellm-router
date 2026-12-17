package fitness

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const module = "github.com/alexei-led/litellm-model-router/service"

func TestPackageBoundaries(t *testing.T) {
	check := scan(t, filepath.Join("..", ".."), standardPackages(t))
	for _, violation := range check {
		t.Error(violation)
	}
}

func TestBoundaryViolations(t *testing.T) {
	got := scan(t, "testdata", standardPackages(t))
	for _, want := range []string{
		"R1 internal/policy/bad.go: forbidden import net/http",
		"R1 internal/policy/bad.go: forbidden import example.invalid/thirdparty",
		"R1 internal/policy/bad.go: forbidden reference to time.Now",
		"R1 internal/policy: reaches internal/state",
		"R2 internal/policy/bad.go: names contract.Block",
		"R3 internal/relay/relay.go: imports internal/state",
		"R3 internal/turn/turn.go: imports internal/state/sub",
		"R4 internal/flow/flow.go: imports internal/state/statetest",
		"R4 internal/policy/bad.go: imports internal/contract/fixture",
		"R6 internal/flow/concrete.go: names records.Writer",
		"R6 internal/flow/concrete.go: names receipt.New",
		"R7 internal/flow/raw_json.go: raw JSON decode via encoding/json.Unmarshal",
		"R7 internal/flow/raw_json.go: raw JSON decode via encoding/json.NewDecoder",
		"R7 internal/flow/raw_json.go: raw JSON decode via encoding/json/v2.UnmarshalRead",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s; got %v", want, got)
		}
	}
	for _, violation := range got {
		if strings.HasPrefix(violation, "R3 internal/state/sub/") {
			t.Errorf("same-tree state import should be allowed: %s", violation)
		}
	}
}

func standardPackages(t *testing.T) map[string]bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "go", "list", "std").Output()
	if err != nil {
		t.Fatalf("go list std: %v", err)
	}
	std := make(map[string]bool)
	for path := range strings.FieldsSeq(string(out)) {
		std[path] = true
	}
	return std
}

func scan(t *testing.T, root string, std map[string]bool) []string {
	t.Helper()
	var violations []string
	graph := make(map[string][]string)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (entry.Name() == "testdata" || entry.Name() == "vendor" || strings.HasPrefix(entry.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		pkg := filepath.ToSlash(filepath.Dir(rel))
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		imports, found := inspectFile(file, pkg, rel, std)
		violations = append(violations, found...)
		graph[pkg] = append(graph[pkg], imports...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for pkg := range graph {
		if !pure(pkg) {
			continue
		}
		seen := map[string]bool{pkg: true}
		var visit func(string)
		visit = func(path string) {
			for _, dep := range graph[path] {
				if seen[dep] {
					continue
				}
				seen[dep] = true
				if sideEffectTree(dep) != "" || inPackage(dep, "internal/flow") || inPackage(dep, "internal/server") || inPackage(dep, "internal/receipt") {
					violations = append(violations, fmt.Sprintf("R1 %s: reaches %s", pkg, dep))
				}
				visit(dep)
			}
		}
		visit(pkg)
	}
	slices.Sort(violations)
	return violations
}

func inspectFile(file *ast.File, pkg, name string, std map[string]bool) ([]string, []string) {
	var deps, violations []string
	add := func(rule, message string) { violations = append(violations, rule+" "+name+": "+message) }
	aliases := make(map[string]string)
	allowRawJSON := rawJSONAllowed(name)
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		dep, local := strings.CutPrefix(path, module+"/")
		if local {
			deps = append(deps, dep)
		}
		alias := filepath.Base(path)
		if path == "encoding/json/v2" {
			alias = "json"
		}
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		if !allowRawJSON && alias == "." && jsonDecodePackage(path) {
			add("R7", "dot import of "+path+" hides raw JSON decode")
		}
		if alias != "_" && alias != "." {
			aliases[alias] = path
		}
		if pure(pkg) {
			if forbiddenImport(path) || (!local && !std[path]) {
				add("R1", "forbidden import "+path)
			}
			if path == "time" && alias == "." {
				add("R1", "dot import of time hides clock references")
			}
		}
		if tree := sideEffectTree(dep); local && tree != "" && tree != sideEffectTree(pkg) && pkg != "internal/flow" && pkg != "cmd/router" {
			add("R3", "imports "+dep)
		}
		if local && inPackage(pkg, "internal/server") && !slices.Contains([]string{"internal/contract", "internal/flow", "internal/receipt"}, dep) {
			add("R5", "imports "+dep)
		}
		if local && (inPackage(dep, "internal/contract/fixture") || inPackage(dep, "internal/state/statetest")) {
			add("R4", "imports "+dep)
		}
		if local && dep == "internal/contract" && alias == "." && !projectionOwner(pkg) {
			add("R2", "dot import of contract hides projection types")
		}
		if local && inPackage(pkg, "internal/flow") && alias == "." && (dep == "internal/records" || dep == "internal/receipt") {
			add("R6", "dot import of "+dep+" hides concrete port implementations")
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		sel, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		path := aliases[id.Name]
		if !allowRawJSON && jsonDecodePackage(path) && slices.Contains([]string{"Unmarshal", "UnmarshalRead", "UnmarshalDecode", "NewDecoder"}, sel.Sel.Name) {
			add("R7", "raw JSON decode via "+path+"."+sel.Sel.Name)
		}
		switch path {
		case "time":
			if pure(pkg) && slices.Contains([]string{"Now", "Since", "Sleep"}, sel.Sel.Name) {
				add("R1", "forbidden reference to time."+sel.Sel.Name)
			}
		case module + "/internal/contract":
			if !projectionOwner(pkg) && slices.Contains([]string{"Block", "BlockType", "Message", "SystemBlock", "Tool", "ToolActivity"}, sel.Sel.Name) {
				add("R2", "names contract."+sel.Sel.Name)
			}
		case module + "/internal/records":
			if inPackage(pkg, "internal/flow") && (sel.Sel.Name == "Writer" || sel.Sel.Name == "NewWriter") {
				add("R6", "names records."+sel.Sel.Name)
			}
		case module + "/internal/receipt":
			if inPackage(pkg, "internal/flow") && (sel.Sel.Name == "Signer" || sel.Sel.Name == "New") {
				add("R6", "names receipt."+sel.Sel.Name)
			}
		}
		return true
	})
	return deps, violations
}

func jsonDecodePackage(path string) bool {
	return path == "encoding/json" || path == "encoding/json/v2" || path == "encoding/json/jsontext"
}

// R7 routes new JSON input through contract's decoders. Keep existing raw
// bindings only at the boundary whose compatibility rules require them.
func rawJSONAllowed(name string) bool {
	switch name {
	case "internal/contract/decode.go", "internal/contract/json_syntax.go": // Contract scanner and binding.
	case "internal/contract/fixture/load.go", "internal/contract/fixture/match.go": // Test-only fixture envelopes and matchers (R4).
	case "internal/protocol/protocol.go": // Access to opaque output_config after projection admission.
	case "internal/protocol/ops.go": // Locally marshaled catalog patch values.
	case "internal/rating/wire.go": // Vendor JSON and embedded prompts have their own compatibility rules.
	case "internal/state/redis/store.go": // Split a record just marshaled by the service for CAS.
	default:
		return false
	}
	return true
}

func inPackage(path, name string) bool { return path == name || strings.HasPrefix(path, name+"/") }
func pure(path string) bool {
	switch path {
	case "internal/contract", "internal/catalog", "internal/protocol", "internal/turn", "internal/policy":
		return true
	}
	return false
}
func sideEffectTree(path string) string {
	for _, tree := range [...]string{"internal/state", "internal/rating", "internal/records"} {
		if inPackage(path, tree) {
			return tree
		}
	}
	return ""
}
func projectionOwner(path string) bool {
	return path == "internal/contract" || path == "internal/protocol"
}
func forbiddenImport(path string) bool {
	return inPackage(path, "net") || inPackage(path, "os") || inPackage(path, "database") || inPackage(path, "math/rand") ||
		path == "io/fs" || path == "syscall" || path == "crypto/rand"
}
