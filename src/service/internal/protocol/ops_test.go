package protocol_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

func TestOpsOrder(t *testing.T) {
	catalog := fixtureCatalog{"model": {"medium": json.RawMessage(`{
		"/output_config/effort":"medium", "/thinking/budget_tokens":256,
		"/thinking/type":"enabled", "/thinking":{}
	}`)}}
	view := protocol.TurnView{Messages: []protocol.Message{
		{Ordinal: 0, Role: "assistant"},
		{Ordinal: 1, Role: "assistant"},
		{Ordinal: 2, Role: "user", Parts: []protocol.Part{{Kind: protocol.KindImage}, {Kind: protocol.KindText, Text: "nothink"}}},
		{Ordinal: 3, Role: "assistant"},
	}}
	d := protocol.Decision{
		Model: new("model"), Effort: "medium", StripThinking: []int{1, 0},
		StripKeyword: &protocol.KeywordStrip{Ordinal: 2, Keyword: "nothink"},
	}
	patch, history, err := protocol.Ops(view, d, catalog)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, json.RawMessage(`[
		{"op":"set","path":"/thinking","value":{}},
		{"op":"set","path":"/thinking/type","value":"enabled"},
		{"op":"set","path":"/thinking/budget_tokens","value":256},
		{"op":"set","path":"/output_config/effort","value":"medium"}
	]`), patch)
	assertJSON(t, json.RawMessage(`[
		{"op":"strip_thinking","ordinals":[0,1]},
		{"op":"strip_keyword","ordinal":2,"keyword":"nothink"}
	]`), history)
	if !slices.Equal(d.StripThinking, []int{1, 0}) {
		t.Fatal("Ops reordered decision input")
	}

	d = protocol.Decision{StripKeyword: d.StripKeyword}
	patch, history, err = protocol.Ops(view, d, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertJSON(t, json.RawMessage(`[]`), patch)
	assertJSON(t, json.RawMessage(`[{"op":"strip_keyword","ordinal":2,"keyword":"nothink"}]`), history)
}

func TestOpsRejectsInvalidDecisions(t *testing.T) {
	const keyword = "nothink"
	view := protocol.TurnView{Messages: []protocol.Message{
		{Ordinal: 0, Role: "user", Parts: []protocol.Part{{Kind: protocol.KindText, Text: keyword + " first"}}},
		{Ordinal: 1, Role: "user", Parts: []protocol.Part{
			{Kind: protocol.KindText, Text: keyword + ", punctuation"},
			{Kind: protocol.KindText, Text: keyword + " later text"},
		}},
		{Ordinal: 2, Role: "assistant", Parts: []protocol.Part{{Kind: protocol.KindThinking}}},
	}}
	catalog := fixtureCatalog{"m": {"low": json.RawMessage(`{}`), "high": json.RawMessage(`null`), "max": json.RawMessage(`[]`)}}
	for _, tc := range []struct {
		name string
		d    protocol.Decision
		cat  protocol.EffortCatalog
		want string
	}{
		{"missing catalog", protocol.Decision{Model: new("m"), Effort: "low"}, nil, "requires a catalog"},
		{"unknown alias", protocol.Decision{Model: new("absent"), Effort: "low"}, catalog, "unknown model alias"},
		{"missing effort", protocol.Decision{Model: new("m"), Effort: "medium"}, catalog, "is not configured"},
		{"null effort", protocol.Decision{Model: new("m"), Effort: "high"}, catalog, "must be a JSON object"},
		{"array effort", protocol.Decision{Model: new("m"), Effort: "max"}, catalog, "cannot unmarshal array"},
		{"user ordinal", protocol.Decision{Model: new("m"), Effort: "low", StripThinking: []int{1}}, catalog, "must be an assistant"},
		{"negative ordinal", protocol.Decision{Model: new("m"), Effort: "low", StripThinking: []int{-1}}, catalog, "must be an assistant"},
		{"thinking strip with invalid ordinal", protocol.Decision{StripThinking: []int{99}}, nil, "must be an assistant message"},
		{"not last user", protocol.Decision{StripKeyword: &protocol.KeywordStrip{Ordinal: 0, Keyword: keyword}}, nil, "must be the last user message"},
		{"punctuation", protocol.Decision{StripKeyword: &protocol.KeywordStrip{Ordinal: 1, Keyword: keyword}}, nil, "ASCII space or end of text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch, history, err := protocol.Ops(view, tc.d, tc.cat)
			if err == nil || !strings.Contains(err.Error(), tc.want) || patch != nil || history != nil {
				t.Fatalf("Ops = %v, %v, %v; want no ops and %q", patch, history, err, tc.want)
			}
		})
	}
}
