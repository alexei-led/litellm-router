package policy

import (
	"math"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

func TestEstimatedInputTokensWithMissingAndFullSizes(t *testing.T) {
	for _, tc := range []struct {
		name string
		view protocol.TurnView
		want int
	}{
		{"missing sizes", protocol.TurnView{TextChars: 4005, ProjectedSystemChars: 4000}, 1002},
		{"full sizes", protocol.TurnView{TextChars: 4005, ProjectedSystemChars: 4000, SystemChars: new(5000), ToolsChars: 4000}, 2252},
		{"undersized system", protocol.TurnView{TextChars: 4005, ProjectedSystemChars: 4000, SystemChars: new(2)}, 1002},
		{"full tool result", protocol.TurnView{TextChars: 8004, ProjectedToolResultChars: 8000, ToolResultChars: new(12000)}, 3001},
		{"undersized tool result", protocol.TurnView{TextChars: 8004, ProjectedToolResultChars: 8000, ToolResultChars: new(2)}, 2001},
		{"all sizes, one rounding", protocol.TurnView{TextChars: 4, ProjectedSystemChars: 1, ProjectedToolResultChars: 2, ToolsChars: 1, SystemChars: new(5), ToolResultChars: new(9), ToolUseChars: 3, ThinkingChars: 1}, 5},
		{"tool arguments alone", protocol.TurnView{ToolUseChars: 5}, 2},
		{"thinking alone", protocol.TurnView{ThinkingChars: 9}, 3},
		{"maximum sizes", protocol.TurnView{TextChars: 1, ToolsChars: 2147483647, SystemChars: new(2147483647), ToolResultChars: new(2147483647)}, 1610612736},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EstimatedInputTokens(tc.view); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestEstimatedInputTokensSaturateAtNativeMax(t *testing.T) {
	size := uint64(math.MaxInt32)
	view, err := protocol.View(contract.Projection{
		Messages: []contract.Message{}, MaxTokens: 32,
		ToolsChars: &size, SystemChars: &size, ToolResultChars: &size, ToolUseChars: &size, ThinkingChars: &size,
	})
	if err != nil {
		t.Fatal(err)
	}
	// ceil(5 * 2147483647 / 4) exceeds MaxInt on 32-bit systems.
	want := min(int64(2684354559), int64(math.MaxInt))
	if got := EstimatedInputTokens(view); int64(got) != want {
		t.Fatalf("got %d, want %d", got, want)
	}
}

func TestEstimatedInputCountsFullSystemOnce(t *testing.T) {
	text := "hello"
	size := uint64(5000)
	view, err := protocol.View(contract.Projection{
		System:      []contract.SystemBlock{{Type: contract.BlockText, Text: strings.Repeat("x", 4000)}},
		SystemChars: &size,
		Messages:    []contract.Message{{Role: "user", Content: []contract.Block{{Type: contract.BlockText, Text: &text}}}},
		MaxTokens:   32,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := EstimatedInputTokens(view); got != 1252 {
		t.Fatalf("got %d, want 1252", got)
	}
}

func TestOlderAdapterUsesProjectedToolResult(t *testing.T) {
	text, id, isError := strings.Repeat("x", 8000), "toolu_test", false
	size := uint64(24000)
	result := contract.Block{Type: contract.BlockToolResult, Text: &text, ToolUseID: &id, IsError: &isError}
	p := contract.Projection{Messages: []contract.Message{{Role: "user", Content: []contract.Block{result}}, {Role: "user", Content: []contract.Block{result}}}, MaxTokens: 32}
	old, err := protocol.View(p)
	if err != nil {
		t.Fatal(err)
	}
	p.ToolResultChars = &size
	current, err := protocol.View(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := EstimatedInputTokens(old); got != 4000 {
		t.Fatalf("older adapter: %d", got)
	}
	if got := EstimatedInputTokens(current); got != 6000 {
		t.Fatalf("full result: %d", got)
	}
}

func TestToolAndSystemSizeProtectMove(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		for _, tc := range []struct {
			name                      string
			tools, system, toolResult uint64
			window                    int
			want                      contract.CatalogName
		}{
			{"no extra input", 0, 0, 0, 1000000, "a"},
			{"large tools", 400000, 0, 0, 1000000, "b"},
			{"large system", 0, 400000, 0, 1000000, "b"},
			{"large tool result", 0, 0, 400000, 1000000, "b"},
			{"context exceeded", 400000, 0, 0, 1000, ""},
			{"tool result context exceeded", 0, 0, 400000, 1000, ""},
		} {
			t.Run(string(engine)+"/"+tc.name, func(t *testing.T) {
				in := sizeGateInput(t, engine, .00005, tc.window, tc.window)
				text := "hello"
				view, err := protocol.View(contract.Projection{Messages: []contract.Message{{Role: "user", Content: []contract.Block{{Type: contract.BlockText, Text: &text}}}}, MaxTokens: 32, ToolsChars: &tc.tools, SystemChars: &tc.system, ToolResultChars: &tc.toolResult})
				if err != nil {
					t.Fatal(err)
				}
				in.View = view
				d := chooseTest(t, in)
				if value(d.Selected).Model != tc.want {
					t.Fatalf("got %+v outcome %s, want %s", d.Selected, d.Outcome, tc.want)
				}
			})
		}
	}
}

func sizeGateInput(t *testing.T, engine contract.RolloutEngine, capUSD float64, moveWindow, stayWindow int) Input {
	t.Helper()
	in := baseInput(t)
	in.Catalog = testCatalog(t, func(c map[string]any) {
		c["rollout"] = map[string]string{"state": "live", "engine": string(engine)}
		c["mode"], c["baselineTier"] = "cost", "high"
		c["policy"] = map[string]any{"cashCapUsd": capUSD}
		c["routes"].(map[string]any)["high"] = map[string]string{"model": "b", "effort": "low"}
		delete(c, "fallbacks")
		a := c["models"].(map[string]any)["a"].(map[string]any)
		b := c["models"].(map[string]any)["b"].(map[string]any)
		a["id"], a["provider"], a["cache"] = "deepseek-flash", "deepseek", map[string]string{"mode": "explicit"}
		delete(a, "cacheRead")
		a["capability"], a["contextWindow"], b["contextWindow"] = map[string]int{"low": 1}, moveWindow, stayWindow
		b["id"], b["input"], b["output"], b["cacheRead"] = "claude-sonnet-5-5", 100, 100, 10
		b["capability"] = map[string]int{"low": 3, "high": 3}
	})
	in.AllowedModels, in.Cost = []string{"a", "b"}, nil
	in.Scope.Pin = &contract.Pin{M: "b", E: "low", D: "p", P: "p", Own: new(false), Tier: new(contract.TierHigh)}
	in.Scope.Vote = &contract.Vote{T: 2, M: 1, Dwell: 8, L: []contract.VoteEntry{{Tier: "low", N: 2, K: 2}}}
	in.Scope.Auto = &contract.AutoState{Demand: new(uint8(3)), RoutedDemand: new(3.0)}
	in.Advice, in.CompletedSince = definite(contract.TierLow), true
	b, _ := in.Catalog.Model("b")
	in.Scope.Cache = map[string]contract.CacheObservation{CacheIdentity(b, "", "low", in.Catalog.CacheFor("b")): {At: 1000000, Reads: 512, Out: 32}}
	return in
}

func TestAssistantSizeGateBoundaries(t *testing.T) {
	// 5 text + 2021 argument + 1046 thinking characters = 768 input tokens.
	// At $1/M and a 2x write this costs $0.001536. With max_tokens = 32
	// it also exactly fills the permitted 80% of a 1000-token window.
	const writeUSD = .001536
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		for _, pin := range []string{"incumbent", "no pin"} {
			for _, tc := range []struct {
				name              string
				capUSD            float64
				window            int
				toolUse, thinking uint64
				blocked           bool
			}{
				{"cash equal", writeUSD, 10000, 2021, 1046, false},
				{"cash over", writeUSD, 10000, 2022, 1046, true},
				{"context equal", 2, 1000, 2021, 1046, false},
				{"context over", 2, 1000, 2021, 1047, true},
			} {
				t.Run(string(engine)+"/"+pin+"/"+tc.name, func(t *testing.T) {
					in := sizeGateInput(t, engine, tc.capUSD, tc.window, 10000)
					if pin == "no pin" {
						in.Scope = contract.ScopeSnapshot{N: new(uint64(1))}
						in.AllowedModels = []string{"a"}
					}
					view, err := protocol.View(contract.Projection{
						Messages: []contract.Message{
							{Role: "assistant", Content: []contract.Block{
								{Type: contract.BlockThinking, SignatureSHA256: new(strings.Repeat("a", 64))},
								{Type: contract.BlockToolUse, Name: new("Check"), ID: new("demo"), Act: new(contract.ToolRead)},
							}},
							{Role: "user", Content: []contract.Block{{Type: contract.BlockText, Text: new("hello")}}},
						},
						MaxTokens: 32, ToolUseChars: &tc.toolUse, ThinkingChars: &tc.thinking,
					})
					if err != nil {
						t.Fatal(err)
					}
					in.View = view
					d := chooseTest(t, in)
					if !tc.blocked {
						if value(d.Selected).Model != "a" || d.Estimate == nil || d.Estimate.Cost.Move.ColdWriteUSD != writeUSD {
							t.Fatalf("expected move at equality: %+v, cost %+v", d.Selected, d.Estimate)
						}
					} else if pin == "no pin" {
						if d.Selected != nil || d.Reason != contract.ReasonGateRejected {
							t.Fatalf("expected alias passthrough, got %+v (%s)", d.Selected, d.Reason)
						}
					} else if value(d.Selected).Model != "b" || (d.Outcome == "cash-gate") != (tc.capUSD == writeUSD) {
						t.Fatalf("expected incumbent, got %+v (%s)", d.Selected, d.Outcome)
					}
				})
			}
		}
	}
}
