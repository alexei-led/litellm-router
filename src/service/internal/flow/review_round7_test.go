package flow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

const round7Continuation = "018bcfe5-6800-7000-8000-000000000022"
const round7Winner = "018bcfe5-6800-7000-8000-000000000044"

func TestExpiredRunRejectsIncompatibleSameDomainPin(t *testing.T) {
	for _, tc := range []struct {
		name         string
		review, held bool
	}{
		{name: "own history"},
		{name: "different provider on review", review: true},
		{name: "different-provider default when run is held", review: true, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, old := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			cfg := row.Given.Catalog.Value
			other := cfg.Models["route-other"]
			other.Domain = new(contract.CatalogName("mock-a"))
			if tc.review {
				cfg.Policy = json.RawMessage(`{"reviewEveryRequests":3}`)
			} else {
				other.Provider = "mock-a"
				other.Extra["requiresOwnHistory"] = json.RawMessage(`true`)
			}
			cfg.Models["route-other"] = other
			cfg.AliasDefaults["router/pin-low"] = "route-small"
			row.Given.Catalog.Value = cfg
			d.Catalogs = fixtureCatalog(t, row)
			now := fixedClock()
			d.Now = func() time.Time { return now }
			mem := state.NewMemory(d.Now)
			rec, _, err := old.Read(t.Context(), scopeOf(req))
			if err != nil {
				t.Fatal(err)
			}
			mem.Put(scopeOf(req), rec, time.Hour)
			d.Store = mem
			req.RequestedModel = "router/pin-low"
			req.AllowedModels = append(req.AllowedModels, req.RequestedModel)
			f := New(d, Options{})
			first, err := f.Route(t.Context(), req)
			if err != nil || value(first.Model) != "route-other" {
				t.Fatalf("open on B: %+v, %v", first, err)
			}
			now = now.Add(11 * time.Minute)
			if tc.held {
				if err = mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-other"), time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			appendToolLoop(t, &req)
			req.AttemptID = round7Continuation
			wantReason := contract.ReasonPinned
			if tc.review {
				req.RequestedModel = "router/auto"
				wantReason = contract.ReasonReview
			}
			next, err := f.Route(t.Context(), req)
			if tc.held {
				if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("must not serve a different provider when B is held: %+v, %v", next, err)
				}
				return
			}
			if err != nil || value(next.Model) != "route-other" || next.Reason != wantReason {
				t.Fatalf("resume on B rather than the incompatible settled pin: %+v, %v", next, err)
			}
		})
	}
}

type overlapRestage struct {
	state.Store
	before func(context.Context, [32]byte) error
	calls  int
}

func (s *overlapRestage) Commit(ctx context.Context, key [32]byte, in state.CommitInput) (state.CommitResult, error) {
	if in.AttemptID == round7Continuation && in.Restage {
		s.calls++
		if s.calls == 1 {
			if err := s.before(ctx, key); err != nil {
				return state.CommitResult{}, err
			}
		}
	}
	return s.Store.Commit(ctx, key, in)
}

func stageRound7Winner(ctx context.Context, s state.Store, key [32]byte) error {
	rec, _, err := s.Read(ctx, key)
	if err != nil {
		return err
	}
	_, err = s.Begin(ctx, key, state.BeginInput{AttemptID: round7Winner, Lineage: *rec.Lin,
		Continuation: true, AliasDefault: contract.Pending{M: "route-small", E: "low", D: "mock-a", P: "mock-a", Own: new(false)}, PendingTTL: time.Minute, ScopeTTL: time.Hour})
	return err
}

func TestUnavailableRestageRetriesOnlyWithoutNewerRoute(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		newer      bool
	}{
		{name: "late settlement", want: "route-small"},
		{name: "newer stage", want: "route-other", newer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, mem := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			row.Given.Catalog.Value.AliasDefaults["router/pin-low"] = "route-small"
			d.Catalogs = fixtureCatalog(t, row)
			req.RequestedModel = "router/pin-low"
			req.AllowedModels = append(req.AllowedModels, req.RequestedModel)
			f := New(d, Options{})
			first, err := f.Route(t.Context(), req)
			if err != nil || value(first.Model) != "route-other" {
				t.Fatalf("open on B: %+v, %v", first, err)
			}
			opened := autoRead(t, mem, req)
			opened.EffortTurn = 3
			mem.Put(scopeOf(req), opened, time.Hour)
			if err = mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-other"), time.Minute); err != nil {
				t.Fatal(err)
			}
			store := &overlapRestage{Store: mem, before: func(ctx context.Context, key [32]byte) error {
				if tc.newer {
					return stageRound7Winner(ctx, mem, key)
				}
				return f.Outcome(ctx, contract.Outcome{Receipt: first.Receipt, Kind: contract.OutcomeSuccess, Served: &contract.Served{ModelGroup: "route-other", ModelID: "test", APIBase: "http://127.0.0.1"}})
			}}
			d.Store = store
			appendToolLoop(t, &req)
			req.AttemptID = round7Continuation
			if _, err = New(d, Options{}).Route(t.Context(), req); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("want unavailable, got %v", err)
			}
			rec, _, err := mem.Read(t.Context(), scopeOf(req))
			if err != nil || value(rec.Run).M != tc.want || rec.Pend[req.AttemptID].M != tc.want || rec.Pend[req.AttemptID].PT == tc.newer {
				t.Fatalf("want pending and run on %s: run=%+v pending=%+v err=%v", tc.want, rec.Run, rec.Pend, err)
			}
			if tc.newer && (store.calls != 1 || rec.Pend[round7Winner].M != "route-other") {
				t.Fatalf("winner was not preserved: calls=%d pending=%+v", store.calls, rec.Pend)
			}
			wantTurn := 0
			if tc.newer {
				wantTurn = opened.EffortTurn
			}
			if rec.EffortTurn != wantTurn {
				t.Fatalf("passthrough restage used the wrong replay fence: %d, want %d", rec.EffortTurn, wantTurn)
			}
		})
	}
}

func TestConflictReuseRejectsRemovedRunModel(t *testing.T) {
	d, req, old := setup(t, "cross-provider-new-ask")
	row := loadCase(t, "cross-provider-new-ask")
	cfg := row.Given.Catalog.Value
	cfg.AliasDefaults["router/pin-low"] = "route-small"
	d.Catalogs = fixtureCatalog(t, row)
	now := fixedClock()
	d.Now = func() time.Time { return now }
	mem := state.NewMemory(d.Now)
	rec, _, err := old.Read(t.Context(), scopeOf(req))
	if err != nil {
		t.Fatal(err)
	}
	mem.Put(scopeOf(req), rec, time.Hour)
	d.Store = mem
	req.RequestedModel = "router/pin-low"
	req.AllowedModels = append(req.AllowedModels, req.RequestedModel)
	first, err := New(d, Options{}).Route(t.Context(), req)
	if err != nil || value(first.Model) != "route-other" {
		t.Fatalf("open on B: %+v, %v", first, err)
	}
	now = now.Add(11 * time.Minute)
	other := cfg.Models["route-other"]
	other.GatewayModel, other.ID = "route-alternate", "route-alternate"
	cfg.Models["route-other"] = other
	d.Catalogs = fixtureCatalog(t, row)
	d.Store = &overlapRestage{Store: mem, before: func(ctx context.Context, key [32]byte) error { return stageRound7Winner(ctx, mem, key) }}
	appendToolLoop(t, &req)
	req.AttemptID = round7Continuation
	req.AllowedModels = append(req.AllowedModels, "route-alternate")
	if reply, err := New(d, Options{}).Route(t.Context(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want unavailable, got %+v, %v", reply, err)
	}
	rec, _, err = mem.Read(t.Context(), scopeOf(req))
	if err != nil || value(rec.Run).M != "route-small" || rec.Pend[req.AttemptID].M != "route-small" {
		t.Fatalf("passthrough staging: %+v, %v", rec, err)
	}
}

func TestReviewReselectionRecordsHold(t *testing.T) {
	d, req, mem := setup(t, "cross-provider-new-ask")
	row := loadCase(t, "cross-provider-new-ask")
	cfg := row.Given.Catalog.Value
	cfg.Policy = []byte(`{"reviewEveryRequests":3}`)
	cfg.AliasDefaults["router/pin-low"] = "route-small"
	other := cfg.Models["route-other"]
	other.GatewayModel, other.ID = "route-alternate", "route-alternate"
	cfg.Models["route-alternate"] = other
	cfg.CandidateOrder = append(cfg.CandidateOrder, "route-alternate")
	row.Given.Catalog.Value = cfg
	d.Catalogs = fixtureCatalog(t, row)
	req.RequestedModel = "router/pin-low"
	req.AllowedModels = append(req.AllowedModels, req.RequestedModel, "route-alternate")
	f := New(d, Options{})
	first, err := f.Route(t.Context(), req)
	if err != nil || value(first.Model) != "route-other" {
		t.Fatalf("open on B: %+v, %v", first, err)
	}
	if err = mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-other"), time.Minute); err != nil {
		t.Fatal(err)
	}
	sink := new(recordQueueStub)
	d.Records = sink
	appendToolLoop(t, &req)
	req.RequestedModel = "router/auto"
	req.AttemptID = round7Continuation
	d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		return *row.Given.Classifier.Rating, nil
	})
	reviewer := New(d, Options{})
	next, routeErr := reviewer.Route(t.Context(), req)
	if err = reviewer.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if routeErr != nil || next.Reason != contract.ReasonHold || value(next.Model) != "route-alternate" {
		t.Fatalf("held review: %+v, %v", next, routeErr)
	}
	rows := sink.Records()
	if len(rows) != 1 {
		t.Fatalf("records: %v", rows)
	}
	raw, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	var decision records.Decision
	if err = json.Unmarshal(raw, &decision); err != nil {
		t.Fatal(err)
	}
	if decision.Point != records.PointReview || decision.PrimaryReason != contract.ReasonHold || decision.SecondaryReasons[contract.ReasonReview] != 1 {
		t.Fatalf("held review record: %+v", decision)
	}
	key := scopeOf(req)
	rec, _, err := mem.Read(t.Context(), key)
	late := rec.Pend[req.AttemptID].R
	if err != nil || late == nil || late.T != nil || late.Obs == nil || *late.Obs != uint64(len(req.Request.Messages)) {
		t.Fatalf("late review rating must have t=null and the snapshot count: %+v, %v", late, err)
	}
	if err = reviewer.Outcome(t.Context(), contract.Outcome{Receipt: next.Receipt, Kind: contract.OutcomeSuccess, Served: &contract.Served{ModelGroup: "route-alternate", ModelID: "test", APIBase: "http://127.0.0.1"}}); err != nil {
		t.Fatal(err)
	}
	appendToolLoop(t, &req)
	msgs := req.Request.Messages
	msgs[len(msgs)-2].Content[1].ID = new("toolu_next")
	msgs[len(msgs)-1].Content[0].ToolUseID = new("toolu_next")
	req.AttemptID = round7Winner
	consumed, err := f.Route(t.Context(), req)
	if err != nil || value(consumed.Model) != "route-alternate" {
		t.Fatalf("consume late review: %+v, %v", consumed, err)
	}
	after, _, err := mem.Read(t.Context(), key)
	if err != nil || value(after.Vote).T != value(rec.Vote).T+1 || after.Rate == nil || bool(after.Rate.Due) {
		t.Fatalf("late review must advance the decision clock and clear due: vote=%+v rate=%+v err=%v", after.Vote, after.Rate, err)
	}

}

func TestTableRetryRechecksHeldPendingRoute(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		name := "exact"
		if conflict {
			name = "conflict"
		}
		t.Run(name, func(t *testing.T) {
			fixture, held, want := "continuation", "route-small", "route-big"
			if conflict {
				fixture, held, want = "conflict", "route-big", "route-peak"
			}
			d, req, mem := setup(t, fixture)
			if conflict {
				d.Store = &competeOnce{competingStore: competingStore{mem, *loadCase(t, fixture).Given.CommitConflict}}
			} else {
				first, err := New(d, Options{}).Route(t.Context(), req)
				if err != nil || value(first.Model) != held {
					t.Fatalf("opening reply: %+v: %v", first, err)
				}
				req.AttemptID = round7Continuation
			}
			if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, held), time.Minute); err != nil {
				t.Fatal(err)
			}
			reply, err := New(d, Options{}).Route(t.Context(), req)
			if err != nil || value(reply.Model) != want || reply.Reason != contract.ReasonHold {
				t.Fatalf("held retry: %+v: %v", reply, err)
			}
			rec, _, err := mem.Read(t.Context(), scopeOf(req))
			if p := rec.Pend[req.AttemptID]; err != nil || p.PT || p.M != want || p.FB != nil {
				t.Fatalf("held retry pending: %+v: %v", p, err)
			}
		})
	}
}

func TestShadowConflictStagesOnlyCurrentLineageAsPassthrough(t *testing.T) {
	for _, stale := range []bool{false, true} {
		name := "current"
		if stale {
			name = "stale"
		}
		t.Run(name, func(t *testing.T) {
			d, req, mem := setup(t, "shadow")
			winner := state.Record{Ver: new(uint64(10)), Pin: &contract.Pin{M: "route-other", E: "medium", D: "mock-b", P: "mock-b", Own: new(false), Seq: 1}}
			if stale {
				winner.Lin = &contract.Lineage{C: 9, H: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
			}
			mem.Put(scopeOf(req), state.Record{Pin: &contract.Pin{M: "route-big", E: "high", D: "mock-a", P: "mock-a", Own: new(false), Seq: 1}}, time.Hour)
			req.AllowedModels = append(req.AllowedModels, "route-big")
			d.Store = competingStore{mem, winner}
			sink := new(recordQueueStub)
			d.Records = sink
			f := New(d, Options{})
			reply, err := f.Route(t.Context(), req)
			if err != nil || reply.Reason != contract.ReasonShadow || reply.Model != nil || len(reply.Patch) != 0 {
				t.Fatalf("shadow reply: %+v: %v", reply, err)
			}
			rows := sink.Records()
			if len(rows) != 1 {
				t.Fatalf("decision records: %d", len(rows))
			}
			raw, err := json.Marshal(rows[0])
			if err != nil {
				t.Fatal(err)
			}
			var row records.Decision
			if err := json.Unmarshal(raw, &row); err != nil || value(row.Table).Alias != "route-big" || value(row.Table).Effort != "high" || value(row.Selected).Alias != "route-small" {
				t.Errorf("table=%+v served=%+v: %v", row.Table, row.Selected, err)
			}
			rec, _, err := mem.Read(t.Context(), scopeOf(req))
			p, staged := rec.Pend[req.AttemptID]
			if err != nil || staged == stale || staged && (!p.PT || p.M != "route-small" || p.E != "none") {
				t.Fatalf("shadow conflict pending: %+v staged=%t: %v", p, staged, err)
			}
		})
	}
}

type competeOnce struct {
	competingStore
	competed bool
}

func (s *competeOnce) Commit(ctx context.Context, key [32]byte, in state.CommitInput) (state.CommitResult, error) {
	if !s.competed {
		s.competed = true
		return s.competingStore.Commit(ctx, key, in)
	}
	return s.Memory.Commit(ctx, key, in)
}

func TestTableNewAskRetryReselectsAcrossDomains(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		name := "exact"
		if conflict {
			name = "conflict"
		}
		t.Run(name, func(t *testing.T) {
			d, req, mem := setup(t, "conflict")
			row := loadCase(t, "conflict")
			for _, tier := range []contract.Tier{contract.TierMicro, contract.TierLow} {
				row.Given.Catalog.Value.Routes[tier] = contract.CatalogRoute{Model: "route-other", Effort: "medium"}
			}
			d.Catalogs = fixtureCatalog(t, row)
			req.RequestedModel = "router/pin-high"
			req.AllowedModels = []string{req.RequestedModel, "route-big", "route-other"}
			wantClock := value(row.Given.CommitConflict.Vote).T
			if conflict {
				d.Store = &competeOnce{competingStore: competingStore{mem, *row.Given.CommitConflict}}
			} else {
				first, err := New(d, Options{}).Route(t.Context(), req)
				if err != nil || value(first.Model) != "route-big" {
					t.Fatalf("opening reply: %+v: %v", first, err)
				}
				rec, _, err := mem.Read(t.Context(), scopeOf(req))
				if err != nil {
					t.Fatal(err)
				}
				wantClock = value(rec.Vote).T
				req.AttemptID = round7Continuation
			}
			if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-big"), time.Minute); err != nil {
				t.Fatal(err)
			}
			reply, err := New(d, Options{}).Route(t.Context(), req)
			if err != nil || value(reply.Model) != "route-other" || reply.Reason != contract.ReasonHold {
				t.Fatalf("held new ask retry: model=%s reason=%s: %v", value(reply.Model), reply.Reason, err)
			}
			rec, _, err := mem.Read(t.Context(), scopeOf(req))
			p := rec.Pend[req.AttemptID]
			if err != nil || p.M != "route-other" || p.PT || p.V != nil || value(rec.Vote).T != wantClock {
				t.Fatalf("pending=%+v clock=%d, want %d: %v", p, value(rec.Vote).T, wantClock, err)
			}
		})
	}
}

func TestConflictRestageUnavailableRespectsBeginFence(t *testing.T) {
	for _, newer := range []bool{false, true} {
		name := "version bump"
		if newer {
			name = "newer begin"
		}
		t.Run(name, func(t *testing.T) {
			d, req, mem := setup(t, "conflict")
			req.AttemptID = round7Continuation
			winner := loadCase(t, "conflict").Given.CommitConflict
			store := &overlapRestage{Store: &competeOnce{competingStore: competingStore{mem, *winner}}, before: func(ctx context.Context, key [32]byte) error {
				if newer {
					return stageRound7Winner(ctx, mem, key)
				}
				rec, _, err := mem.Read(ctx, key)
				if err == nil {
					rec.Ver = new(value(rec.Ver) + 1)
					mem.Put(key, rec, time.Hour)
				}
				return err
			}}
			d.Store = store
			if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-big"), time.Minute); err != nil {
				t.Fatal(err)
			}
			if _, err := New(d, Options{}).Route(t.Context(), req); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("restage conflict returned %v, want unavailable", err)
			}
			rec, _, err := mem.Read(t.Context(), scopeOf(req))
			p := rec.Pend[req.AttemptID]
			if err != nil || !newer && (!p.PT || p.M != "route-small" || p.E != "none" || value(rec.Run).M != "route-small") ||
				newer && (p.PT || p.M != "route-big" || rec.Pend[round7Winner].Seq != value(rec.N) || value(rec.Run).M != "route-big") {
				t.Fatalf("conflict fallback: pending=%+v newer=%+v run=%+v: %v", p, rec.Pend[round7Winner], rec.Run, err)
			}
		})
	}
}
