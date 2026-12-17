package turn_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestClassify(t *testing.T) {
	prefixes := fixturePrefixes(t)
	for _, prefix := range []string{"<system-reminder>", "<command-name>", "<local-command-stdout>", "This session is being continued from a previous conversation"} {
		t.Run(prefix, func(t *testing.T) {
			v := conversation(user(text(prefix + " details")))
			if got := turn.Classify(v, prefixes); got != turn.Continuation {
				t.Errorf("harness-only point = %q, want continuation", got)
			}
		})
	}
	for _, tt := range []struct {
		name string
		v    protocol.TurnView
		want turn.Point
	}{
		{"no messages", conversation(), turn.None},
		{"empty content", conversation(user()), turn.Continuation},
		{"blank text is still text", conversation(user(text(" "))), turn.NewAsk},
		{"leading whitespace", conversation(user(text(" \n<system-reminder>x</system-reminder>"))), turn.NewAsk},
		{"inline reminder", conversation(user(text("Go <system-reminder>x</system-reminder>"))), turn.NewAsk},
		{"actual ask after harness", conversation(user(text("<system-reminder>x</system-reminder>"), text("Go"))), turn.NewAsk},
		{"tool result and harness", conversation(user(result("a", "ok", false), text("<command-name>done"))), turn.Continuation},
		{"tool result and ask", conversation(user(result("a", "ok", false), text("Go"))), turn.None},
		{"image only", conversation(user(protocol.Part{Kind: protocol.KindImage})), turn.None},
		{"image and ask", conversation(user(protocol.Part{Kind: protocol.KindImage}, text("Describe it"))), turn.NewAsk},
		{"image and tool result", conversation(user(protocol.Part{Kind: protocol.KindImage}, result("a", "ok", false))), turn.None},
		{"assistant last", conversation(user(text("Go")), assistant(text("Done"))), turn.None},
		{"system message after ask", conversation(user(text("Go")), protocol.Message{Role: "system"}), turn.NewAsk},
		{"system message after result", conversation(user(result("a", "ok", false)), protocol.Message{Role: "system"}), turn.Continuation},
		{"system after assistant", conversation(user(text("Go")), assistant(text("Done")), protocol.Message{Role: "system"}), turn.None},
		{"system only", conversation(protocol.Message{Role: "system"}), turn.None},
		{"system in history", conversation(protocol.Message{Role: "system"}, user(text("Go")), protocol.Message{Role: "system"}, protocol.Message{Role: "system"}), turn.NewAsk},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := turn.Classify(tt.v, prefixes); got != tt.want {
				t.Errorf("point = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSpawnAsk(t *testing.T) {
	t.Parallel()
	prefixes := fixturePrefixes(t)
	for _, tt := range []struct {
		name string
		v    protocol.TurnView
		want string
	}{
		{"no messages", conversation(), ""},
		{"non-user at end", conversation(user(text("Go")), assistant(text("Done"))), ""},
		{"trailing system after ask", conversation(user(text("Go")), protocol.Message{Role: "system"}), "Go"},
		{"trailing system after assistant", conversation(user(text("Go")), assistant(text("Done")), protocol.Message{Role: "system"}), ""},
		{"no non-harness text", conversation(user(text("<system-reminder>only"))), ""},
		{"whitespace only", conversation(user(text("\t "), text(" "))), ""},
		{"final user only and preserve whitespace", conversation(user(text("Earlier")), assistant(text("Done")), user(text(" <system-reminder>inline"), result("a", "no", false), text("<command-name>skip"), text("Later "))), " <system-reminder>inline\nLater "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := turn.SpawnAsk(tt.v, prefixes)
			if got != tt.want || ok != (tt.want != "") {
				t.Errorf("SpawnAsk = %q, %v, want %q, %v", got, ok, tt.want, tt.want != "")
			}
		})
	}
	if turn.IsSpawn("child", true) || !turn.IsSpawn("child", false) || turn.IsSpawn("main", false) {
		t.Error("spawn requires a child without a record")
	}
}

func TestReviewDue(t *testing.T) {
	for _, tt := range []struct {
		n, every       uint64
		deferred, want bool
	}{
		{100, 4, false, true},
		{101, 4, false, false},
		{101, 4, true, true},
		{100, 0, false, false},
		{101, 0, true, false},
	} {
		if got := turn.ReviewDue(tt.n, tt.every, tt.deferred); got != tt.want {
			t.Errorf("ReviewDue(%d, %d, %v) = %v, want %v", tt.n, tt.every, tt.deferred, got, tt.want)
		}
	}
}

func TestLineage(t *testing.T) {
	p, err := contract.Decode[contract.Projection]([]byte(`{"max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"Go"}]},{"role":"assistant","content":[{"type":"thinking","signature_sha256":"` + strings.Repeat("a", 64) + `"}]},{"role":"user","content":[{"type":"text","text":"Next"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	v := viewOf(t, p)
	const first = `{"content":[{"text":"Go","type":"text"}],"role":"user"}`
	want := []string{"[]", "[]", "[" + first + "]", "[" + first + `,{"content":[{"type":"thinking"}],"role":"assistant"}]`}
	for n, frame := range want {
		count, hash := turn.Lineage(protocol.TurnView{Messages: v.Messages[:n]})
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(frame)))
		if count != n || hash != digest {
			t.Errorf("lineage of length %d = %d, %s, want %s", n, count, hash, digest)
		}
		if n > 0 {
			if got, ok := turn.PrefixHash(v, n); !ok || got != digest {
				t.Errorf("prefix %d = %q, %v, want %s", n, got, ok, digest)
			}
		}
	}
	for _, n := range []int{-1, 0, len(v.Messages) + 1} {
		if got, ok := turn.PrefixHash(v, n); ok || got != "" {
			t.Errorf("invalid prefix count %d returned %q, %v", n, got, ok)
		}
	}
	_, original := turn.Lineage(v)
	p.Messages[1].Content[0].SignatureSHA256 = new(strings.Repeat("b", 64))
	if _, changed := turn.Lineage(viewOf(t, p)); changed != original {
		t.Error("a thinking signature changed lineage")
	}
	p.Messages = append(p.Messages[:1], p.Messages[2:]...)
	if _, deleted := turn.Lineage(viewOf(t, p)); deleted == original {
		t.Error("deleting an included message kept its lineage hash")
	}
}

func TestTrailingSystemLineage(t *testing.T) {
	f := loadFixture[fixture.RouteCase](t, "route/trailing-system-new-ask.json")
	view := viewOf(t, f.Expect.Projection.Request)
	count, hash := turn.Lineage(view)
	const prefix = `[{"content":[{"text":"Summarize the example.","type":"text"}],"role":"user"}]`
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(prefix)))
	if count != 2 || hash != want {
		t.Errorf("lineage = %d, %s, want 2, %s", count, hash, want)
	}
}

func TestRetryCallIDDoesNotChangeLineage(t *testing.T) {
	f := loadFixture[fixture.RouteCase](t, "route/retry.json")
	p := *f.Expect.Projection
	p.AttemptID = "018bcfe5-6800-7000-8000-000000000001"
	for _, id := range []string{"first-call", "retry-call"} {
		p.CallID = &id
		body, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		request, err := contract.Decode[contract.RouteRequest](body)
		if err != nil {
			t.Fatal(err)
		}
		count, hash := turn.Lineage(viewOf(t, request.Request))
		if want := f.Given.State.Lin; uint64(count) != want.C || hash != want.H { // #nosec G115 -- turn.Lineage returns len of the message slice.
			t.Errorf("lineage on %s = %d, %s, want %+v", id, count, hash, want)
		}
	}
}

func TestProjectedActivity(t *testing.T) {
	vectors := loadFixture[[]fixture.ProjectionVector](t, "vectors/projection.json")
	want := map[string]struct {
		name string
		act  protocol.Act
	}{
		"tool-act-edit-code":  {"Edit", protocol.ActCode},
		"tool-act-edit-docs":  {"Edit", protocol.ActDocs},
		"tool-act-bash-read":  {"Bash", protocol.ActRead},
		"tool-act-bash-check": {"Bash", protocol.ActOps},
	}
	for _, vector := range vectors {
		w, ok := want[vector.Name]
		if !ok {
			continue
		}
		delete(want, vector.Name)
		t.Run(vector.Name, func(t *testing.T) {
			v := viewOf(t, *vector.Expect)
			p := v.Messages[0].Parts[0]
			if p.ToolName != w.name || p.Act != w.act {
				t.Errorf("tool name/activity = %q/%q, want %q/%q", p.ToolName, p.Act, w.name, w.act)
			}
			var block map[string]json.RawMessage
			var message struct{ Content []json.RawMessage }
			if err := json.Unmarshal(v.Messages[0].Canonical, &message); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(message.Content[0], &block); err != nil {
				t.Fatal(err)
			}
			if len(block) != 4 || block["id"] == nil || block["type"] == nil || block["name"] == nil || block["act"] == nil {
				t.Error("expected only type, id, name and act in the canonical tool call")
			}
		})
	}
	if len(want) != 0 {
		t.Errorf("missing vectors: %v", want)
	}
}

func conversation(messages ...protocol.Message) protocol.TurnView {
	return protocol.TurnView{Messages: messages}
}
func user(parts ...protocol.Part) protocol.Message {
	return protocol.Message{Role: "user", Parts: parts}
}
func assistant(parts ...protocol.Part) protocol.Message {
	return protocol.Message{Role: "assistant", Parts: parts}
}
func text(s string) protocol.Part { return protocol.Part{Kind: protocol.KindText, Text: s} }
func result(id, s string, fail bool) protocol.Part {
	return protocol.Part{Kind: protocol.KindToolResult, ToolUseID: id, Text: s, IsError: fail}
}
