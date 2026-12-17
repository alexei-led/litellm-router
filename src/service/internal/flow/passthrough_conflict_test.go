package flow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
)

func TestConflictRetryRequestedModelPassthrough(t *testing.T) {
	for _, requested := range []string{"claude-haiku-5-5", "router/auto"} {
		t.Run(requested, func(t *testing.T) {
			d, first, mem := setup(t, "new-ask")
			h := catalog.NewHolder()
			err := h.Update(tenant, []byte(`{"aliasDefaults":{"router/auto":"claude-sonnet-5-5"},"candidateOrder":["claude-sonnet-5-5"],"models":{"claude-sonnet-5-5":{"id":"claude-sonnet-5-5","gateway_model":"claude-sonnet-5-5","provider":"anthropic","billing":"credits","efforts":{"low":{}}}},"routes":{"micro":{"model":"claude-sonnet-5-5","effort":"low"},"low":{"model":"claude-sonnet-5-5","effort":"low"},"medium":{"model":"claude-sonnet-5-5","effort":"low"},"high":{"model":"claude-sonnet-5-5","effort":"low"}},"classifier":{"active":"ollama","timeoutMs":1500}}`))
			if err != nil {
				t.Fatal(err)
			}
			d.Catalogs = h
			sink := new(recordQueueStub)
			d.Records = sink
			first.RequestedModel = requested
			first.AllowedModels = []string{"router/auto", "claude-sonnet-5-5", "claude-haiku-5-5"}
			newerDone := make(chan struct{})
			d.Store = firstAskConflictStore{Store: mem, attempt: first.AttemptID, newerDone: newerDone}
			started, release := make(chan struct{}), make(chan struct{})
			row := loadCase(t, "new-ask")
			d.Raters = raterFunc(func(ctx context.Context, _ rating.Request) (contract.ClassifierRating, error) {
				close(started)
				select {
				case <-release:
					return *row.Given.Classifier.Rating, nil
				case <-ctx.Done():
					return contract.ClassifierRating{}, ctx.Err()
				}
			})
			f := New(d, Options{Budget: 2 * time.Second, StoreTimeout: 500 * time.Millisecond})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(func() {
				unblock()
				if err := f.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
			type result struct {
				reply contract.RouteReply
				err   error
			}
			opening := make(chan result, 1)
			go func() { reply, err := f.Route(t.Context(), first); opening <- result{reply, err} }()
			select {
			case <-started:
				if requested != "router/auto" {
					close(newerDone)
					t.Fatal("non-alias reached classifier")
				}
			case r := <-opening:
				if requested == "claude-haiku-5-5" && errors.Is(r.err, ErrInvalidRequest) {
					return
				}
				t.Fatalf("first returned early: %+v %v", r.reply, r.err)
			}
			second := first
			second.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
			second.RequestedModel = "router/auto"
			second.Request.Messages = append(slices.Clone(first.Request.Messages), contract.Message{Role: "user", Content: []contract.Block{{Type: "text", Text: new("another synthetic ask")}}})
			busy, err := f.Route(t.Context(), second)
			close(newerDone)
			if err != nil || busy.Reason != contract.ReasonLeaseBusy {
				t.Fatalf("second: %+v %v", busy, err)
			}
			got := <-opening
			if got.err != nil || got.reply.Reason != contract.ReasonConflictReused {
				t.Fatalf("first: %+v %v", got.reply, got.err)
			}
			rec := autoRead(t, mem, first)
			t.Logf("first requested=%s reply model=%v pt=%v reason=%s; second requested=%s reply model=%v pt=%v reason=%s", requested, got.reply.Model, rec.Pend[first.AttemptID].PT, got.reply.Reason, second.RequestedModel, busy.Model, rec.Pend[second.AttemptID].PT, busy.Reason)
			if p := rec.Pend[first.AttemptID]; !p.PT || p.M != "claude-sonnet-5-5" || got.reply.Model != nil {
				t.Fatalf("first did not stage alias default passthrough: %+v pending=%+v", got.reply, p)
			}
			if p := rec.Pend[second.AttemptID]; !p.PT || p.M != "claude-sonnet-5-5" || busy.Model != nil {
				t.Fatalf("second did not stage alias default passthrough: %+v pending=%+v", busy, p)
			}
			rows := sink.Records()
			want := map[string]contract.Reason{first.AttemptID: got.reply.Reason, second.AttemptID: busy.Reason}
			for _, row := range rows {
				raw, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				var record struct {
					AttemptID string          `json:"attempt_id"`
					Reason    contract.Reason `json:"primary_reason"`
					PT        bool            `json:"pt"`
				}
				if err := json.Unmarshal(raw, &record); err != nil || !record.PT || want[record.AttemptID] != record.Reason {
					t.Fatalf("expected passthrough record for each attempt, got %s: %v", raw, err)
				}
				delete(want, record.AttemptID)
			}
			if len(want) != 0 {
				t.Fatalf("missing decision records: %v", want)
			}
		})
	}
}
