package protocol_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

func TestProjectionVectors(t *testing.T) {
	counts := map[string]int{
		"clip-1999": 3998, "clip-2000": 4000, "clip-4000": 8000,
		"clip-4001": 8001, "clip-8000": 12000, "clip-8001": 12000,
		"allowlist": 23, "message-string": 5, "tool-result-default-error": 4,
		"tool-result-joined-text": 7, "tool-result-no-text": 0, "tool-result-clip-after-join": 8000,
		"full-tool-result": 8000, "no-tool-result": 5,
		"assistant-sizes-unicode": 2, "assistant-sizes-omitted": 0,
		"tool-act-edit-docs": 0, "tool-act-edit-code": 0, "tool-act-bash-read": 0, "tool-act-bash-check": 0,
	}
	for _, vector := range load[[]fixture.ProjectionVector](t, "vectors/projection.json") {
		t.Run(vector.Name, func(t *testing.T) {
			if vector.Expect == nil {
				_, err := contract.Decode[contract.Projection](vector.Input)
				assertInvalidPath(t, err, "messages[0].content")
				return
			}
			view, err := protocol.View(*vector.Expect)
			if err != nil {
				t.Fatal(err)
			}
			if want, ok := counts[vector.Name]; !ok || view.TextChars != want {
				t.Fatalf("TextChars = %d, want %d (known vector: %v)", view.TextChars, want, ok)
			}
			if vector.Name == "full-tool-result" && (view.ToolResultChars == nil || *view.ToolResultChars != 9000 || view.ProjectedToolResultChars != 8000) {
				t.Fatalf("tool result sizes = %v, %d", view.ToolResultChars, view.ProjectedToolResultChars)
			}
			if vector.Name == "no-tool-result" && view.ToolResultChars != nil {
				t.Fatal("unexpected tool result size")
			}
			if view.MaxTokens != vector.Expect.MaxTokens || view.HasImages != (vector.Name == "allowlist") {
				t.Fatalf("max_tokens = %d, has_images = %v", view.MaxTokens, view.HasImages)
			}
			assertJSON(t, vector.Expect.Thinking, view.Thinking)
			assertJSON(t, vector.Expect.OutputConfig, view.OutputConfig)
			if vector.Name == "assistant-sizes-unicode" && (view.ToolUseChars != 38 || view.ThinkingChars != 4) {
				t.Fatalf("assistant sizes = %d, %d; want 38, 4", view.ToolUseChars, view.ThinkingChars)
			}
			if vector.Name == "allowlist" {
				older := *vector.Expect
				older.ToolUseChars, older.ThinkingChars = nil, nil
				oldView, err := protocol.View(older)
				if err != nil {
					t.Fatal(err)
				}
				if protocol.Fingerprint(view.Messages[1]) != protocol.Fingerprint(oldView.Messages[1]) {
					t.Fatal("assistant sizes changed the tool-use fingerprint")
				}
				if view.ProjectedToolResultChars != 4 {
					t.Fatalf("projected tool result chars = %d, want 4", view.ProjectedToolResultChars)
				}
				if !slices.Equal(view.System, []string{"System."}) || !slices.Equal(view.Tools, []string{"edit"}) ||
					!slices.Equal(view.ThinkingOrdinals(), []int{1}) || view.Messages[1].Parts[1].Kind != protocol.KindRedactedThinking {
					t.Fatalf("unexpected allowlist view: %s, system %q, tools %q", summary(view), view.System, view.Tools)
				}
			}
		})
	}
}

func TestViewInvalid(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content []contract.Block
		path    string
	}{
		{"null content", nil, "messages[0].content"},
		{"unknown block", []contract.Block{{Type: "unknown"}}, "messages[0].content[0].type"},
		{"missing text", []contract.Block{{Type: contract.BlockText}}, "messages[0].content[0].text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := contract.Projection{Messages: []contract.Message{{Role: "user", Content: tc.content}}, MaxTokens: 10}
			_, err := protocol.View(p)
			assertInvalidPath(t, err, tc.path)
		})
	}
}

func assertInvalidPath(t *testing.T, err error, prefix string) {
	t.Helper()
	var validation *contract.ValidationError
	if !errors.Is(err, contract.ErrInvalidRequest) || !errors.As(err, &validation) || !strings.HasPrefix(validation.Path, prefix) {
		t.Fatalf("error = %v, want invalid_request at %s", err, prefix)
	}
}

func TestCanonicalMessage(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	inputs := []string{
		`{"messages":[{"role":"assistant","content":[{"type":"text","text":"é<>&  \u0001\n\"\\"},{"type":"thinking","signature_sha256":"` + first + `"},{"type":"redacted_thinking","signature_sha256":"` + second + `"}]}],"max_tokens":10}`,
		`{"max_tokens":10,"messages":[{"content":[{"text":"é<>&  \u0001\u000a\"\\","type":"text"},{"signature_sha256":"` + second + `","type":"thinking"},{"signature_sha256":"` + first + `","type":"redacted_thinking"}],"role":"assistant"}]}`,
	}
	want := `{"content":[{"text":"é<>&` + "  " + `\u0001\n\"\\","type":"text"},{"type":"thinking"},{"type":"redacted_thinking"}],"role":"assistant"}`
	for i, input := range inputs {
		p, err := contract.Decode[contract.Projection]([]byte(input))
		if err != nil {
			t.Fatal(err)
		}
		v, err := protocol.View(p)
		if err != nil {
			t.Fatal(err)
		}
		m, ok := v.Last()
		if !ok || m.Ordinal != 0 || string(m.Canonical) != want {
			t.Fatalf("canonical %d = %q, want %q", i, m.Canonical, want)
		}
		if m.Parts[1].SignatureSHA256 != *p.Messages[0].Content[1].SignatureSHA256 {
			t.Fatal("thinking signature should survive in the view only")
		}
		if got := v.TextBlocks(0); !slices.Equal(got, []string{"é<>&  \x01\n\"\\"}) {
			t.Fatalf("TextBlocks = %q", got)
		}
	}
}

func TestViewWithoutConversation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		messages []contract.Message
	}{
		{"empty", []contract.Message{}},
		{"system only", []contract.Message{{Role: "system", Content: []contract.Block{{Type: contract.BlockText, Text: new("Instructions")}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := protocol.View(contract.Projection{Messages: tc.messages})
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := v.Last(); ok || v.HasAssistant() {
				t.Fatal("view has a conversation message")
			}
			if v.TextBlocks(len(v.Messages)) != nil || v.TextBlocks(-1) != nil {
				t.Fatal("view returned text outside message bounds")
			}
		})
	}
}

func TestFingerprintVectors(t *testing.T) {
	for _, vector := range load[[]fixture.FingerprintVector](t, "vectors/fingerprint.json") {
		t.Run(vector.Name, func(t *testing.T) {
			message := protocol.Message{Role: "assistant"}
			for _, raw := range vector.Input {
				var block struct {
					Kind protocol.Kind `json:"type"`
					Text string        `json:"text"`
					ID   string        `json:"id"`
				}
				if err := json.Unmarshal(raw, &block); err != nil {
					t.Fatal(err)
				}
				message.Parts = append(message.Parts, protocol.Part{Kind: block.Kind, Text: block.Text, ToolUseID: block.ID})
			}
			if got := protocol.Fingerprint(message); got != vector.Expect {
				t.Fatalf("fingerprint = %s, want %s", got, vector.Expect)
			}
		})
	}
}
