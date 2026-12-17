package flow

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
)

func TestAssistantSizesOnlyAffectEstimate(t *testing.T) {
	row := loadCase(t, "cross-provider-new-ask")
	type observed struct {
		lineage    contract.Lineage
		classifier rating.Request
		history    []contract.History
	}
	run := func(olderAdapter bool, wantTokens int) observed {
		t.Helper()
		deps, req, memory := setup(t, row.Name)
		// Complete the tool loop with the summary and a new user ask.
		p := loadCase(t, "recovered-continuation").Expect.Projection.Request
		summary := req.Request.Messages[1]
		summary.Content = summary.Content[1:]
		p.Messages = append(p.Messages, summary, req.Request.Messages[2])
		if olderAdapter {
			p.ToolUseChars, p.ThinkingChars = nil, nil
		}
		req.Request = p
		calls := make(chan rating.Request, 1)
		deps.Raters = raterFunc(func(_ context.Context, r rating.Request) (contract.ClassifierRating, error) {
			select {
			case calls <- r:
			default:
				t.Error("unexpected second classifier call")
			}
			return *row.Given.Classifier.Rating, nil
		})
		var compared bool
		deps.Cost = func(in policy.CostInput) policy.CostEstimate {
			if in.Stay.Model == "route-small" && in.Move.Model == "route-other" {
				compared = true
				if in.Tokens != wantTokens {
					t.Errorf("pre-strip input tokens = %d, want %d", in.Tokens, wantTokens)
				}
			}
			return policy.CostEstimate{Known: true, Stay: policy.Arm{Known: true, HorizonUSD: 1}, Move: policy.Arm{Known: true, HorizonUSD: .25}}
		}
		sink := new(recordQueueStub)
		deps.Records = sink
		f := New(deps, Options{})
		reply, err := f.Route(t.Context(), req)
		if closeErr := f.Close(t.Context()); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil || !compared || value(reply.Model) != "route-other" || len(reply.History) != 1 || reply.History[0].Op != contract.HistoryStripThinking {
			t.Fatalf("expected cross-provider move with a strip: %+v, %v", reply, err)
		}
		rec, ok, err := memory.Read(t.Context(), scopeOf(req))
		if err != nil || !ok || rec.Lin == nil || rec.Lin.C != 5 || len(calls) != 1 {
			t.Fatalf("lineage=%+v, classifier calls=%d, err=%v", rec.Lin, len(calls), err)
		}
		rows := sink.Records()
		raw, err := json.Marshal(rows)
		if err != nil || len(rows) != 1 || strings.Contains(string(raw), "tool_use_chars") || strings.Contains(string(raw), "thinking_chars") {
			t.Fatalf("unexpected decision record %s: %v", raw, err)
		}
		return observed{*rec.Lin, <-calls, reply.History}
	}
	// 106 projected/definition characters, plus 20 argument and 18 thinking characters.
	old, current := run(true, 27), run(false, 36)
	if old.classifier.CurrentRequest != "Now list the examples." || !reflect.DeepEqual(old, current) {
		t.Fatalf("counts changed lineage, classifier input or history: %+v vs %+v", old, current)
	}
}
