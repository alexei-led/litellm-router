package flow

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func TestFirstAskConflictKeepsLateRating(t *testing.T) {
	t.Run("table, success before rate", func(t *testing.T) { checkFirstAskConflict(t, false, false) })
	t.Run("auto, rate before success", func(t *testing.T) { checkFirstAskConflict(t, true, false) })
	t.Run("retry unavailable", func(t *testing.T) { checkFirstAskConflict(t, false, true) })
}

type firstAskConflictStore struct {
	state.Store
	attempt   string
	newerDone <-chan struct{}
	abandon   bool
}

func (s firstAskConflictStore) Commit(ctx context.Context, scope [32]byte, in state.CommitInput) (state.CommitResult, error) {
	if in.AttemptID == s.attempt && !in.Restage {
		select {
		case <-s.newerDone:
		case <-ctx.Done():
			return state.CommitResult{}, ctx.Err()
		}
	}
	return s.Store.Commit(ctx, scope, in)
}

func (s firstAskConflictStore) Begin(ctx context.Context, scope [32]byte, in state.BeginInput) (state.BeginResult, error) {
	if s.abandon && in.ConflictRetry {
		return state.BeginResult{}, state.ErrUnavailable
	}
	return s.Store.Begin(ctx, scope, in)
}

func checkFirstAskConflict(t *testing.T, auto, abandon bool) {
	t.Helper()
	d, first, mem := setup(t, "new-ask")
	newerDone := make(chan struct{})
	d.Store = firstAskConflictStore{Store: mem, attempt: first.AttemptID, newerDone: newerDone, abandon: abandon}
	row := loadCase(t, "new-ask")
	if auto {
		row = autoCase(t)
	}
	row.Given.Catalog.Path = nil
	row.Given.Catalog.Value.AliasDefaults["router/other"] = "route-other"
	d.Catalogs = fixtureCatalog(t, row, `{"active":"ollama","deadlineMs":150,"timeoutMs":1500}`)
	started, release := make(chan struct{}), make(chan struct{})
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
	type routeResult struct {
		reply contract.RouteReply
		err   error
	}
	opening := make(chan routeResult, 1)
	go func() {
		reply, err := f.Route(t.Context(), first)
		opening <- routeResult{reply, err}
	}()
	select {
	case <-started:
	case r := <-opening:
		t.Fatalf("first ask returned before starting classifier: %s: %v", r.reply.Reason, r.err)
	}
	second := first
	second.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
	second.RequestedModel = "router/other"
	second.AllowedModels = append(slices.Clone(first.AllowedModels), "router/other")
	second.Request.Messages = append(slices.Clone(first.Request.Messages), contract.Message{Role: "user", Content: []contract.Block{{Type: "text", Text: new("another synthetic ask")}}})
	busy, err := f.Route(t.Context(), second)
	close(newerDone)
	if err != nil || busy.Reason != contract.ReasonLeaseBusy {
		t.Fatalf("second ask: %s: %v", busy.Reason, err)
	}
	got := <-opening
	if abandon {
		if !errors.Is(got.err, ErrUnavailable) {
			t.Fatalf("failed retry: %v", got.err)
		}
		unblock()
		f.work.Wait()
		rec := autoRead(t, mem, first)
		if rec.Lease != nil || rec.Rate != nil {
			t.Fatalf("abandoned retry retained a lease or rating: %+v", rec)
		}
		return
	}
	if got.err != nil || got.reply.Reason != contract.ReasonConflictReused {
		t.Fatalf("first ask: %s: %v", got.reply.Reason, got.err)
	}
	// The older fallback must not re-anchor the longer transcript. Stage
	// another tool request in that transcript before the old ask settles.
	before := autoRead(t, mem, first)
	old := before.Pend[first.AttemptID]
	if old.C != 1 || old.Seq != 0 || before.Pend[second.AttemptID].Seq == 0 || before.Run.P != "mock-b" {
		t.Fatalf("older retry changed the newer run: pending=%+v run=%+v", old, before.Run)
	}
	next := second
	next.AttemptID = "018bcfe5-6800-7000-8000-000000000023"
	steps := loadCase(t, "continuation").Expect.Projection.Request.Messages
	next.Request.Messages = append(slices.Clone(second.Request.Messages), steps[1], steps[2])
	routeOK(t, f, next)
	before = autoRead(t, mem, first)
	if p := before.Pend[next.AttemptID]; p.Seq == 0 || p.P != "mock-b" || before.Run.P != "mock-b" {
		t.Fatalf("interleaved continuation left the newer domain: pending=%+v run=%+v", p, before.Run)
	}
	if auto {
		unblock()
		f.work.Wait()
		rec, ok, err := mem.Read(t.Context(), scopeOf(first))
		pending := rec.Pend[first.AttemptID]
		if err != nil || !ok || rec.Rate != nil || pending.R == nil || !bool(pending.R.Due) {
			t.Fatalf("late advice must stay pending until success: %+v: %v", rec, err)
		}
	}
	if err := f.Outcome(t.Context(), contract.Outcome{Receipt: got.reply.Receipt, Kind: contract.OutcomeSuccess,
		Served:            &contract.Served{ModelGroup: "route-small", ModelID: "mock-deployment", APIBase: "http://127.0.0.1"},
		Usage:             &contract.Usage{Input: 20, Output: 4},
		OutputFingerprint: new("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
	}); err != nil {
		t.Fatal(err)
	}
	unblock()
	f.work.Wait()
	rec, ok, err := mem.Read(t.Context(), scopeOf(first))
	if err != nil || !ok || rec.Lease != nil || rec.Rate == nil || !bool(rec.Rate.Due) || rec.Lin.C != 4 {
		t.Fatalf("late rating not durable on extended lineage: %+v: %v", rec, err)
	}
	const firstSeq = 1
	wantVote := contract.VoteEntry{Tier: row.Given.Classifier.Rating.Tier, N: firstSeq, K: rec.Rate.K}
	if rec.Rate.N != firstSeq || value(rec.Rate.T) != 1 || rec.Rate.K == 0 || rec.Vote.T != 0 || !slices.Equal(rec.Vote.L, []contract.VoteEntry{wantVote}) {
		t.Fatalf("rating and vote lost the originating ask's sequence or clock: rate=%+v vote=%+v", rec.Rate, rec.Vote)
	}
	if !reflect.DeepEqual(rec.Pin, before.Pin) || !reflect.DeepEqual(rec.Run, before.Run) ||
		rec.Vote.M != before.Vote.M || rec.Vote.Dwell != before.Vote.Dwell || rec.Vote.From != before.Vote.From ||
		!reflect.DeepEqual(rec.Vote.Route, before.Vote.Route) || !reflect.DeepEqual(rec.Cache, before.Cache) || !reflect.DeepEqual(rec.Prov, before.Prov) {
		t.Fatalf("older success wrote routing observations: %+v", rec)
	}
	next.AttemptID = "018bcfe5-6800-7000-8000-000000000024"
	steps = loadCase(t, "continuation").Expect.Projection.Request.Messages
	steps[1].Content[0].ID = new("toolu_next")
	steps[2].Content[0].ToolUseID = new("toolu_next")
	next.Request.Messages = append(next.Request.Messages, steps[1], steps[2])
	continued, err := f.Route(t.Context(), next)
	after := autoRead(t, mem, first)
	pending := after.Pend[next.AttemptID]
	if err != nil || continued.Reason != contract.ReasonLateRating || pending.Seq == 0 || pending.P != "mock-b" {
		t.Fatalf("late-rated continuation: %s pending=%+v: %v", continued.Reason, pending, err)
	}
	if pending.V != nil || after.Vote.T != rec.Vote.T || !slices.Equal(after.Vote.L, rec.Vote.L) {
		t.Fatalf("late-rating consumption must not tick or vote again: pending=%+v vote=%+v", pending, after.Vote)
	}
}
