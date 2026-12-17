package flow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestTableOverrideSkipsRatingAndLease(t *testing.T) {
	for _, name := range []string{"pin-model"} {
		for _, scoped := range []bool{false, true} {
			suffix := "/stateless"
			if scoped {
				suffix = "/scoped"
			}
			t.Run(name+suffix, func(t *testing.T) {
				d, req, mem := setup(t, name)
				if !scoped {
					req.Identity.Session = nil
				}
				st := &countingStore{Store: mem}
				d.Store = st
				calls := make(chan struct{}, 1)
				d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
					calls <- struct{}{}
					return contract.ClassifierRating{}, nil
				})
				f := New(d, Options{})
				rep, err := f.Route(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				if err = f.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				if len(calls) != 0 || st.acquired {
					t.Errorf("override called classifier %d times, acquired lease: %t", len(calls), st.acquired)
				}
				if rep.Reason != contract.ReasonPinModel {
					t.Errorf("override missing: %+v", rep)
				}
			})
		}
	}
}

type countingStore struct {
	state.Store
	acquired  bool
	commits   int
	lastBegin state.BeginResult
}

func (s *countingStore) Begin(ctx context.Context, key [32]byte, in state.BeginInput) (state.BeginResult, error) {
	result, err := s.Store.Begin(ctx, key, in)
	s.acquired = s.acquired || result.AcquiredLease
	s.lastBegin = result
	return result, err
}

func (s *countingStore) Commit(ctx context.Context, key [32]byte, in state.CommitInput) (state.CommitResult, error) {
	s.commits++
	return s.Store.Commit(ctx, key, in)
}

func TestPinnedFallbackStagesWithoutCommit(t *testing.T) {
	d, req, mem := setup(t, "continuation")
	row := loadCase(t, "hold-ordered")
	d.Catalogs = fixtureCatalog(t, row)
	req.AllowedModels = append(req.AllowedModels, "standin-group")
	st := &countingStore{Store: mem}
	d.Store = st
	rep, err := New(d, Options{}).Route(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	rec, _, err := mem.Read(t.Context(), scopeOf(req))
	if err != nil {
		t.Fatal(err)
	}
	if st.commits != 0 || len(rep.Fallbacks) != 1 || rep.Fallbacks[0].Model != "standin-group" || value(rec.Pend[req.AttemptID].FB).M != "standin-group" {
		t.Fatalf("commits=%d, reply=%+v, pending=%+v", st.commits, rep, rec.Pend[req.AttemptID])
	}
}

func TestTableReviewUsesModeInterval(t *testing.T) {
	d, req, _ := setup(t, "continuation")
	row := loadCase(t, "hold-ordered")
	row.Given.Catalog.Value.Policy = json.RawMessage(`{"reviewEveryRequests":0}`)
	row.Given.Catalog.Value.Extra["modes"] = json.RawMessage(`{"cost":{"policy":{"reviewEveryRequests":2}}}`)
	row.Given.Catalog.Value.AliasDefaults["router/auto-cost"] = "route-small"
	d.Catalogs = fixtureCatalog(t, row)
	req.RequestedModel = "router/auto-cost"
	rep, err := New(d, Options{}).Route(t.Context(), req)
	if err != nil || rep.Reason != contract.ReasonReview {
		t.Fatalf("reply reason %q, err=%v", rep.Reason, err)
	}
}

func TestThinkingStillStrippedAfterPinSettles(t *testing.T) {
	d, req, mem := setup(t, "cross-provider-new-ask")
	rec, _, err := mem.Read(t.Context(), scopeOf(req))
	if err != nil {
		t.Fatal(err)
	}
	rec.Pin = &contract.Pin{M: "route-other", E: "medium", D: "mock-b", P: "mock-b", Own: new(false), Tier: new(contract.TierLow), Seq: 1}
	view, err := protocol.View(req.Request)
	if err != nil {
		t.Fatal(err)
	}
	n, h := turn.Lineage(view)
	rec.Lin = &contract.Lineage{C: uint64(n), H: h, Turn: string(turn.Classify(view, nil))} // #nosec G115 -- turn.Lineage returns len(view.Messages).
	mem.Put(scopeOf(req), rec, time.Hour)
	rep, err := New(d, Options{}).Route(t.Context(), req)
	if err != nil || value(rep.Model) != "route-other" || len(rep.History) != 1 {
		t.Fatalf("routing settled pin with original foreign history: %+v, %v", rep, err)
	}
}

func TestKeywordRetryStripsAgain(t *testing.T) {
	d, req, _ := setup(t, "classifier-unavailable-keyword")
	f := New(d, Options{})
	first, err := f.Route(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
	second, err := f.Route(t.Context(), req)
	if err != nil || len(second.History) != 1 || second.History[0].Op != contract.HistoryStripKeyword || value(second.History[0].Keyword) != "nothink" || value(second.Model) != value(first.Model) {
		t.Fatalf("first %+v, retry %+v, err=%v", first, second, err)
	}
}

func TestStatelessRouteHonorsTenantHold(t *testing.T) {
	d, req, mem := setup(t, "no-scope")
	row := loadCase(t, "new-ask")
	d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		return *row.Given.Classifier.Rating, nil
	})
	f := New(d, Options{})
	first, err := f.Route(t.Context(), req)
	if err != nil || first.Model == nil {
		t.Fatalf("unheld route: %+v, %v", first, err)
	}
	if err = mem.SetHold(t.Context(), state.ModelHoldKey(tenant, *first.Model), time.Minute); err != nil {
		t.Fatal(err)
	}
	second, err := f.Route(t.Context(), req)
	if err != nil || value(second.Model) == *first.Model {
		t.Fatalf("held route: %+v, %v", second, err)
	}
}

func TestCostUnknownCounterMatchesDecisionCause(t *testing.T) {
	f := New(Deps{}, Options{})
	claims := receipt.Claims{}
	d := policy.Decision{Reason: contract.ReasonNewAsk, Estimate: &policy.Estimate{}}
	f.recordDecision(claims, nil, contract.Rollout{}, records.PointNewAsk, d, nil, policy.Selection{}, nil, nil, nil)
	if got := f.Counters()["cost_unknown"]; got != 0 {
		t.Fatalf("missing estimates counted as a cost_unknown decision: %d", got)
	}
}

func TestMeasuredOutcomeWarmsGatewayCost(t *testing.T) {
	d, req, mem := setup(t, "pin-model")
	row := loadCase(t, "hold-ordered")
	row.Given.Catalog.Value.Extra["cache"] = json.RawMessage(`{"mode":"automatic","effortScope":"separate"}`)
	m := row.Given.Catalog.Value.Models["route-big"]
	m.Extra["input"] = json.RawMessage(`1`)
	m.Extra["output"] = json.RawMessage(`2`)
	m.Extra["cacheRead"] = json.RawMessage(`0.1`)
	row.Given.Catalog.Value.Models["route-big"] = m
	d.Catalogs = fixtureCatalog(t, row)
	f := New(d, Options{})
	for _, id := range []string{attemptID, "018bcfe5-6800-7000-8000-000000000022"} {
		req.AttemptID = id
		rep, err := f.Route(t.Context(), req)
		if err != nil || value(rep.Model) != "route-big" {
			t.Fatalf("reply %+v, %v", rep, err)
		}
		err = f.Outcome(t.Context(), contract.Outcome{Receipt: rep.Receipt, Kind: contract.OutcomeSuccess, Served: &contract.Served{ModelGroup: "route-big", ModelID: "opaque-deployment", APIBase: "http://127.0.0.1"}, Usage: &contract.Usage{Input: 20, Output: 4, CacheRead: 10}})
		if err != nil {
			t.Fatal(err)
		}
	}
	rec, _, err := mem.Read(t.Context(), scopeOf(req))
	if err != nil {
		t.Fatal(err)
	}
	c, _ := d.Catalogs.Get(tenant)
	arm := policy.Selection{Alias: "route-big", Model: "route-big", Effort: contract.EffortHigh}
	estimates := policy.GatewayCost(policy.CostInput{Catalog: c, Stay: arm, Move: arm, Tokens: 30, Horizon: 1, Now: fixedClock(), Observations: rec.Cache})
	if !estimates.Known || !estimates.Stay.Warm || estimates.Stay.FirstUSD <= 0 {
		t.Fatalf("cache %v, estimates %+v", rec.Cache, estimates)
	}
}

func TestShadowRecordsOnlyConsumedLateRating(t *testing.T) {
	for _, retry := range []bool{false, true} {
		name := "consume"
		if retry {
			name = "retry"
		}
		t.Run(name, func(t *testing.T) {
			d, req, mem := setup(t, "late-rating")
			row := loadCase(t, "hold-ordered")
			row.Given.Catalog.Value.Rollout = &contract.Rollout{Engine: contract.RolloutTable, State: contract.RolloutShadow}
			row.Given.Catalog.Value.RoutingEngine = nil
			d.Catalogs = fixtureCatalog(t, row)
			if retry {
				rec, _, err := mem.Read(t.Context(), scopeOf(req))
				if err != nil {
					t.Fatal(err)
				}
				view, err := protocol.View(req.Request)
				if err != nil {
					t.Fatal(err)
				}
				n, h := turn.Lineage(view)
				rec.Lin = &contract.Lineage{C: uint64(n), H: h, Turn: string(turn.Classify(view, nil))} // #nosec G115 -- turn.Lineage returns len(view.Messages).
				mem.Put(scopeOf(req), rec, time.Hour)
			}
			sink := new(recordQueueStub)
			d.Records = sink
			rep, err := New(d, Options{}).Route(t.Context(), req)
			if err != nil || rep.Reason != contract.ReasonShadow {
				t.Fatalf("reply %+v, %v", rep, err)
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
			if (decision.Rating != nil) == retry {
				t.Fatalf("rating for %s: %+v", name, decision.Rating)
			}
		})
	}
}
