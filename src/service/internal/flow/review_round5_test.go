package flow

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func TestUnsettledDomainSurvivesContinuationsAndRetries(t *testing.T) {
	for _, tc := range []struct {
		name             string
		review, conflict bool
		want             contract.Reason
	}{
		{name: "exact retry and another tool turn", want: contract.ReasonPinned},
		{name: "review", review: true, want: contract.ReasonReview},
		{name: "review losing commit", review: true, conflict: true, want: contract.ReasonConflictReused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, mem := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			row.Given.Catalog.Value.AliasDefaults["router/pin-low"] = "route-small"
			row.Given.Catalog.Value.Policy = []byte(`{"reviewEveryRequests":0}`)
			if tc.review {
				row.Given.Catalog.Value.Policy = []byte(`{"reviewEveryRequests":3}`)
			}
			d.Catalogs = fixtureCatalog(t, row)
			req.RequestedModel = "router/pin-low"
			req.AllowedModels = append(req.AllowedModels, req.RequestedModel)
			if tc.conflict {
				d.Store = loseReviewCommit{mem}
			}
			f := New(d, Options{})
			t.Cleanup(func() {
				if err := f.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
			first, err := f.Route(t.Context(), req)
			if err != nil || value(first.Model) != "route-other" {
				t.Fatalf("opening model=%s: %v", value(first.Model), err)
			}
			appendToolLoop(t, &req)
			req.RequestedModel = "router/auto"
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
			check := func(reply contract.RouteReply, err error, want contract.Reason) {
				t.Helper()
				if err != nil || reply.Reason != want || value(reply.Model) != "route-other" || !reflect.DeepEqual(reply.History, []contract.History{{Op: contract.HistoryStripThinking, Ordinals: []uint64{1}}}) {
					t.Errorf("model=%s reason=%s history=%+v: %v; want B, %s and strip [1]", value(reply.Model), reply.Reason, reply.History, err, want)
				}
			}
			next, err := f.Route(t.Context(), req)
			check(next, err, tc.want)
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000023"
			retry, err := f.Route(t.Context(), req)
			check(retry, err, contract.ReasonPinned)
			if !reflect.DeepEqual(next.History, retry.History) {
				t.Error("replayed continuation changed history")
			}
			appendToolLoop(t, &req)
			msgs := req.Request.Messages
			msgs[len(msgs)-2].Content[1].ID = new("toolu_next")
			msgs[len(msgs)-1].Content[0].ToolUseID = new("toolu_next")
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000024"
			last, err := f.Route(t.Context(), req)
			wantLast := contract.ReasonPinned
			if tc.conflict {
				wantLast = contract.ReasonConflictReused
			}
			check(last, err, wantLast)
		})
	}
}

type loseReviewCommit struct{ state.Store }

func (s loseReviewCommit) Commit(ctx context.Context, key [32]byte, in state.CommitInput) (state.CommitResult, error) {
	if in.Point == contract.ReasonReview {
		in.Ver--
	}
	return s.Store.Commit(ctx, key, in)
}

type stallAfterCommit struct{ state.Store }

func (s stallAfterCommit) Commit(ctx context.Context, key [32]byte, in state.CommitInput) (state.CommitResult, error) {
	res, err := s.Store.Commit(ctx, key, in)
	if err == nil && !res.Conflict {
		<-ctx.Done()
	}
	return res, err
}

func TestLateReplyCountsOnlyStagedDecision(t *testing.T) {
	for _, stage := range []bool{false, true} {
		d, req, mem := setup(t, "pin-model")
		opts := Options{Budget: 80 * time.Millisecond, StoreTimeout: time.Second}
		if stage {
			d.Store = stallAfterCommit{mem}
		} else {
			opts.Budget = time.Millisecond
		}
		f := New(d, opts)
		if _, err := f.Route(t.Context(), req); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("deadline: %v", err)
		}
		rec, _, err := mem.Read(t.Context(), scopeOf(req))
		if err != nil {
			t.Fatal(err)
		}
		_, found := rec.Pend[req.AttemptID]
		want := uint64(0)
		if stage {
			want = 1
		}
		if found != stage || f.Counters()["late_reply_staged"] != want {
			t.Errorf("staged=%t, late count=%d, want staged=%t, count=%d", found, f.Counters()["late_reply_staged"], stage, want)
		}
	}
}

func TestTableReplayPassthroughWithDifferentSettledPin(t *testing.T) {
	d, req, mem := setup(t, "classifier-unavailable-ineligible-pin")
	f := New(d, Options{})
	first, err := f.Route(t.Context(), req)
	if err != nil || first.Reason != contract.ReasonClassifierUnavailable || first.Model != nil || len(first.Patch) != 0 {
		t.Fatalf("opening reply: %+v: %v", first, err)
	}
	rec, ok, err := mem.Read(t.Context(), scopeOf(req))
	p := rec.Pend[req.AttemptID]
	if err != nil || !ok || value(rec.Pin).M != "route-big" || p.M != "route-small" || p.E != "none" || !p.PT {
		t.Fatalf("pin=%+v pending=%+v: %v", rec.Pin, p, err)
	}
	req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
	replay, err := f.Route(t.Context(), req)
	if err != nil || replay.Reason != contract.ReasonPinned || replay.Model != nil || len(replay.Patch) != 0 || len(replay.Fallbacks) != 0 {
		t.Fatalf("exact replay: %+v: %v", replay, err)
	}
}

func TestTableReplayPassthroughWithDefaultSettledPin(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		name := "exact retry"
		if conflict {
			name = "conflict retry"
		}
		t.Run(name, func(t *testing.T) {
			d, req, mem := setup(t, "classifier-unavailable-ineligible-pin")
			key := scopeOf(req)
			rec, ok, err := mem.Read(t.Context(), key)
			if err != nil || !ok {
				t.Fatalf("read scope: %t: %v", ok, err)
			}
			rec.Pin = &contract.Pin{M: "route-small", E: "none", D: "mock-a", P: "mock-a", Own: new(false), Seq: 1}
			mem.Put(key, rec, time.Hour)
			if conflict {
				d.Store = commitThenConflict{mem}
			}
			f := New(d, Options{})
			check := func(want contract.Reason) {
				t.Helper()
				reply, err := f.Route(t.Context(), req)
				if err != nil || reply.Reason != want || reply.Model != nil || len(reply.Patch) != 0 || len(reply.Fallbacks) != 0 {
					t.Fatalf("reply: %+v: %v; want passthrough with reason %s", reply, err, want)
				}
				current, _, err := mem.Read(t.Context(), key)
				if err != nil || !current.Pend[req.AttemptID].PT {
					t.Fatalf("unmarked staged passthrough: %+v: %v", current.Pend[req.AttemptID], err)
				}
			}
			if conflict {
				check(contract.ReasonConflictReused)
				return
			}
			check(contract.ReasonClassifierUnavailable)
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
			check(contract.ReasonPinned)
		})
	}
}

type commitThenConflict struct{ state.Store }

func (s commitThenConflict) Commit(ctx context.Context, key [32]byte, in state.CommitInput) (state.CommitResult, error) {
	in.AttemptID = "018bcfe5-6800-7000-8000-000000000099"
	res, err := s.Store.Commit(ctx, key, in)
	res.Conflict = true
	return res, err
}

func TestTableReplayPreservesExplicitDefaultStandIn(t *testing.T) {
	d, req, mem := setup(t, "hold-ordered")
	row := loadCase(t, "hold-ordered")
	row.Given.Catalog.Value.AliasDefaults["router/auto"] = "standin-group"
	d.Catalogs = fixtureCatalog(t, row)
	req.Request.OutputConfig = json.RawMessage(`{"effort":"low"}`)
	key := scopeOf(req)
	mem.Put(key, state.Record{Pin: &contract.Pin{M: "route-small", E: "low", D: "mock-a", P: "mock-a", Own: new(false)}}, time.Hour)
	if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-small"), time.Minute); err != nil {
		t.Fatal(err)
	}
	f := New(d, Options{})
	first, err := f.Route(t.Context(), req)
	if err != nil || first.Reason != contract.ReasonHold || value(first.Model) != "standin-group" || len(first.Patch) == 0 {
		t.Fatalf("opening stand-in: %+v: %v", first, err)
	}
	current, _, err := mem.Read(t.Context(), key)
	p := current.Pend[req.AttemptID]
	if err != nil || p.PT || p.M != "standin-group" || p.E != "low" || p.Tier != nil || p.FB != nil {
		t.Fatalf("explicit default-shaped pending: %+v: %v", p, err)
	}
	req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
	reply, err := f.Route(t.Context(), req)
	if err != nil || value(reply.Model) != value(first.Model) || !reflect.DeepEqual(reply.Patch, first.Patch) {
		t.Fatalf("explicit replay: %+v: %v", reply, err)
	}
}
