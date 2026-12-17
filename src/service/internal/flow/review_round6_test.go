package flow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func TestResumeDomainRunAfterPendingExpires(t *testing.T) {
	for _, tc := range []struct {
		name           string
		settled, gated bool
		alternate      string
	}{
		{name: "no settled pin"}, {name: "different settled domain", settled: true}, {name: "all candidates gated out", settled: true, gated: true},
		{name: "held anchor selects another eligible model", settled: true, alternate: "held"},
		{name: "removed anchor resolves the run domain", settled: true, alternate: "removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, old := setup(t, "cross-provider-new-ask")
			rec, _, err := old.Read(t.Context(), scopeOf(req))
			if err != nil {
				t.Fatal(err)
			}
			if !tc.settled {
				rec.Pin = nil
			}
			now := fixedClock()
			d.Now = func() time.Time { return now }
			mem := state.NewMemory(d.Now)
			mem.Put(scopeOf(req), rec, 4*time.Hour)
			d.Store = mem
			row := loadCase(t, "cross-provider-new-ask")
			row.Given.Catalog.Value.AliasDefaults["router/pin-low"] = "route-small"
			d.Catalogs = fixtureCatalog(t, row)
			req.RequestedModel = "router/pin-low"
			req.AllowedModels = append(req.AllowedModels, req.RequestedModel)
			f := New(d, Options{})
			first, err := f.Route(t.Context(), req)
			if err != nil || value(first.Model) != "route-other" {
				t.Fatalf("opening model=%s: %v", value(first.Model), err)
			}
			if tc.gated {
				if err = mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-other"), time.Minute); err != nil {
					t.Fatal(err)
				}
			} else {
				now = now.Add(11 * time.Minute)
			}
			want := "route-other"
			if tc.alternate != "" {
				cfg := row.Given.Catalog.Value
				other := cfg.Models["route-other"]
				other.GatewayModel, other.ID = "route-alternate", "route-alternate"
				if tc.alternate == "removed" {
					cfg.Models["route-other"] = other
				} else {
					cfg.Models["route-alternate"] = other
					cfg.CandidateOrder = append(cfg.CandidateOrder, "route-alternate")
					if err = mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-other"), time.Minute); err != nil {
						t.Fatal(err)
					}
				}
				row.Given.Catalog.Value = cfg
				d.Catalogs = fixtureCatalog(t, row)
				f = New(d, Options{})
				want = "route-alternate"
				req.AllowedModels = append(req.AllowedModels, want)
			}
			appendToolLoop(t, &req)
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
			next, err := f.Route(t.Context(), req)
			if tc.gated {
				if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("gated route: %+v, %v", next, err)
				}
				stored, _, err := mem.Read(t.Context(), scopeOf(req))
				if err != nil || stored.Pend[req.AttemptID].M != "route-small" || stored.Run == nil || stored.Run.D != "mock-a" {
					t.Fatalf("passthrough staging: %+v, %v", stored, err)
				}
			} else if err != nil || value(next.Model) != want || len(next.History) != 1 || len(next.History[0].Ordinals) != 1 || next.History[0].Ordinals[0] != 1 {
				t.Fatalf("resume B with its last thinking intact: %+v, %v", next, err)
			}
		})
	}
}

type stageOtherDomainOnReview struct{ state.Store }

func (s stageOtherDomainOnReview) Commit(ctx context.Context, key [32]byte, in state.CommitInput) (state.CommitResult, error) {
	if in.Point != contract.ReasonReview {
		return s.Store.Commit(ctx, key, in)
	}
	// A concurrent continuation can advance the record before the review commits.
	rec, _, err := s.Read(ctx, key)
	if err != nil {
		return state.CommitResult{}, err
	}
	winner := state.BeginInput{AttemptID: "018bcfe5-6800-7000-8000-000000000044", Lineage: contract.Lineage{C: rec.Lin.C + 1, H: strings.Repeat("a", 64)}, PrefixHash: func(int) (string, bool) { return rec.Lin.H, true }, NewAsk: true, Engine: contract.RolloutTable, LeaseTTL: time.Minute, PendingTTL: time.Minute, ScopeTTL: time.Hour}
	// The winner's fresh ask acquires a lease after the losing review's lease is released.
	if _, err = s.Store.Rate(ctx, key, state.RateInput{AttemptID: in.AttemptID, ScopeTTL: time.Hour}); err != nil {
		return state.CommitResult{}, err
	}
	b, err := s.Begin(ctx, key, winner)
	if err != nil {
		return state.CommitResult{}, err
	}
	changed, err := s.Store.Commit(ctx, key, state.CommitInput{AttemptID: winner.AttemptID, Ver: b.Ver, Point: b.Reason, Pending: contract.Pending{M: "route-small", E: "low", D: "mock-a", P: "mock-a", Own: new(false)}, PendingTTL: time.Minute, ScopeTTL: time.Hour})
	if err != nil || changed.Conflict {
		return changed, err
	}
	return s.Store.Commit(ctx, key, in)
}

func TestStaleConflictRendersFirstBeginHistory(t *testing.T) {
	d, req, mem := setup(t, "cross-provider-new-ask")
	row := loadCase(t, "cross-provider-new-ask")
	row.Given.Catalog.Value.AliasDefaults["router/pin-low"] = "route-small"
	row.Given.Catalog.Value.Policy = []byte(`{"reviewEveryRequests":3}`)
	d.Catalogs = fixtureCatalog(t, row)
	d.Store = stageOtherDomainOnReview{mem}
	req.RequestedModel = "router/pin-low"
	req.AllowedModels = append(req.AllowedModels, req.RequestedModel)
	f := New(d, Options{})
	first, err := f.Route(t.Context(), req)
	if err != nil || value(first.Model) != "route-other" {
		t.Fatalf("opening B: %+v, %v", first, err)
	}
	err = f.Outcome(t.Context(), contract.Outcome{Receipt: first.Receipt, Kind: contract.OutcomeSuccess, Served: &contract.Served{ModelGroup: "route-other", ModelID: "opaque-deployment", APIBase: "http://127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	appendToolLoop(t, &req)
	req.RequestedModel = "router/auto"
	req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
	next, err := f.Route(t.Context(), req)
	if err != nil || next.Reason != contract.ReasonConflictReused || value(next.Model) != "route-other" || len(next.History) != 1 || len(next.History[0].Ordinals) != 1 || next.History[0].Ordinals[0] != 1 {
		t.Errorf("stale retry should keep B thinking: %+v, %v", next, err)
	}
	rec, _, err := mem.Read(t.Context(), scopeOf(req))
	if err != nil || rec.Run == nil || rec.Run.D != "mock-a" {
		t.Fatalf("winning run: %+v, %v", rec.Run, err)
	}
}
