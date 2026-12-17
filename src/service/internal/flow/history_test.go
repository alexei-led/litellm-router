package flow

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func assertThinkingOff(t *testing.T, reply contract.RouteReply, ordinals ...uint64) {
	t.Helper()
	want := []contract.Patch{
		{Op: contract.PatchRemove, Path: contract.PathThinking},
		{Op: contract.PatchRemove, Path: contract.PathOutputConfigEffort},
	}
	if !reflect.DeepEqual(reply.Patch, want) {
		t.Fatalf("thinking-off patches = %+v, want %+v", reply.Patch, want)
	}
	if len(ordinals) == 0 && len(reply.History) == 0 {
		return
	}
	wantHistory := []contract.History{{Op: contract.HistoryStripThinking, Ordinals: ordinals}}
	if !reflect.DeepEqual(reply.History, wantHistory) {
		t.Fatalf("thinking-off history = %+v, want %+v", reply.History, wantHistory)
	}
}

func TestRecoverySurvivesRetriesAndStopsOnNewAsk(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		t.Run(string(engine), func(t *testing.T) {
			d, req, _ := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			row.Given.Catalog.Value.Rollout.Engine = engine
			row.Given.Catalog.Value.RoutingEngine = nil
			row.Given.Catalog.Value.ActivityRouting = new(contract.ActivityRoutingOn)
			row.Given.Catalog.Value.AliasDefaults["router/other"] = "route-other"
			row.Given.Catalog.Value.Extra["cache"] = json.RawMessage(`{"mode":"automatic","effortScope":"separate"}`)
			d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
			now := fixedClock()
			d.Now = func() time.Time { return now }
			mem := state.NewMemory(d.Now)
			d.Store = mem
			sink := new(recordQueueStub)
			d.Records = sink
			appendToolLoop(t, &req)
			req.Request.OutputConfig = json.RawMessage(`{"effort":"medium"}`)
			f := New(d, Options{})
			first := routeOK(t, f, req)
			assertThinkingOff(t, first, 1, 3)
			rows := sink.Records()
			if len(rows) != 1 {
				t.Fatalf("recovery emitted %d decision records, counters=%v", len(rows), f.Counters())
			}
			data, err := json.Marshal(rows[0])
			if err != nil || !strings.Contains(string(data), `"selected":{"alias":"route-small","effort":null}`) {
				t.Fatalf("recovery record must identify alias with no proven effort: %s, %v", data, err)
			}
			if first.Model != nil || len(first.Fallbacks) != 0 || first.Reason != contract.ReasonNewAsk || len(first.History) != 1 {
				t.Fatalf("opening repair = %+v", first)
			}
			before := autoRead(t, mem, req)
			if before.Run.P != "mock-a" || before.Run.E != "" || !before.Lin.Recover || before.Pend[req.AttemptID].E != "" || before.Pend[req.AttemptID].AutoRecovery != (engine == contract.RolloutAuto) {
				t.Fatalf("opening repair staged wrong anchor or effort: %+v, %+v", before.Run, before.Pend)
			}

			other := req
			other.AttemptID, other.RequestedModel, other.AllowedModels = round7Continuation, "router/other", []string{"route-other"}
			for i := range 2 {
				if i > 0 {
					now = now.Add(11 * time.Minute)
				}
				if reply, err := f.Route(t.Context(), other); !errors.Is(err, ErrUnavailable) {
					t.Fatalf("changed alias attempt %d served %+v, err=%v", i, reply, err)
				}
				after := autoRead(t, mem, req)
				if !reflect.DeepEqual(after.Run, before.Run) || !reflect.DeepEqual(after.Lin, before.Lin) || after.Pend[other.AttemptID].Seq != 0 {
					t.Fatalf("rejected opening retry overwrote anchor: %+v, %+v", after.Run, after.Lin)
				}
			}

			other.AllowedModels = req.AllowedModels
			alternate := routeOK(t, f, other)
			assertThinkingOff(t, alternate, 1, 3)
			if value(alternate.Model) != "route-small" || len(alternate.Fallbacks) != 0 {
				t.Fatalf("changed alias did not recheck saved route: %+v", alternate)
			}
			rows = sink.Records()
			if len(rows) != 2 || f.Counters()["record_error"] != 0 {
				t.Fatalf("explicit repair did not emit its record: count=%d counters=%v", len(rows), f.Counters())
			}
			data, err = json.Marshal(rows[1])
			if err != nil || !strings.Contains(string(data), `"attempt_id":"`+other.AttemptID+`"`) ||
				!strings.Contains(string(data), `"table":null,"auto":null,"selected":{"alias":"route-small","effort":null}`) {
				t.Fatalf("explicit repair must record a served alias without a new proposal: %s, %v", data, err)
			}
			if engine == contract.RolloutAuto {
				m := row.Given.Catalog.Value.Models["route-small"]
				m.Extra["autoUse"] = json.RawMessage(`{"balanced":"never"}`)
				row.Given.Catalog.Value.Models["route-small"] = m
				blocked := d
				blocked.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
				if reply, err := New(blocked, Options{}).Route(t.Context(), other); !errors.Is(err, ErrUnavailable) {
					t.Fatalf("opening retry bypassed Auto mode exclusion: %+v: %v", reply, err)
				}
				if got := autoRead(t, mem, req); got.Pend[other.AttemptID].Seq != 0 || got.Run.M != "route-small" {
					t.Fatalf("rejected Auto retry changed the opening route: %+v", got)
				}
			}
			req.AttemptID = round7Winner
			first = routeOK(t, f, req)
			assertThinkingOff(t, first, 1, 3)
			if first.Model != nil || first.Reason != contract.ReasonPinned {
				t.Fatalf("exact retry did not replay alias repair: %+v", first)
			}
			// Reload to the opposite engine before settlement. Only the staged
			// recovery engine determines whether this measured reply sets M.
			wantMeasured := engine == contract.RolloutTable
			row.Given.Catalog.Value.Rollout.Engine = contract.RolloutTable
			if wantMeasured {
				row.Given.Catalog.Value.Rollout.Engine = contract.RolloutAuto
			}
			reloaded := d
			reloaded.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
			if err := New(reloaded, Options{}).Outcome(t.Context(), contract.Outcome{Receipt: first.Receipt, Kind: contract.OutcomeSuccess,
				Served: &contract.Served{ModelGroup: "route-small", ModelID: "mock-deployment", APIBase: "http://127.0.0.1"},
				Usage:  &contract.Usage{Input: 20, Output: 4, CacheRead: 10}}); err != nil {
				t.Fatal(err)
			}
			settled := autoRead(t, mem, req)
			if settled.Pin == nil || settled.Pin.E != "" || settled.Pin.P != "mock-a" || len(settled.Cache) != 0 || (settled.Vote.M == 1) != wantMeasured || settled.Vote.Route != nil || settled.Auto != nil {
				t.Fatalf("repair recorded effort, warmth or policy acknowledgement: pin=%+v vote=%+v cache=%+v auto=%+v", settled.Pin, settled.Vote, settled.Cache, settled.Auto)
			}

			ordinals := []uint64{1, 3}
			for i, id := range []string{"018bcfe5-6800-7000-8000-000000000055", "018bcfe5-6800-7000-8000-000000000066"} {
				ordinals = append(ordinals, []uint64{5, 7}[i])
				appendToolLoop(t, &req)
				for i := range req.Request.Messages[len(req.Request.Messages)-2].Content {
					block := &req.Request.Messages[len(req.Request.Messages)-2].Content[i]
					if block.Type == "tool_use" {
						block.Act = new(contract.ToolActivity("code"))
					}
				}
				req.AttemptID = id
				continuation := routeOK(t, f, req)
				assertThinkingOff(t, continuation, ordinals...)
				if continuation.Model != nil && *continuation.Model != "route-small" {
					t.Fatalf("recovered continuation moved: %+v", continuation)
				}
			}
			// Lineage hashes exclude the final message, so these two requests
			// have the same hash and count despite different turn classifications.
			ask := req
			ask.AttemptID = "018bcfe5-6800-7000-8000-000000000077"
			ask.Request.Messages = append([]contract.Message(nil), req.Request.Messages...)
			ask.Request.Messages[len(ask.Request.Messages)-1] = loadCase(t, "new-ask").Expect.Projection.Request.Messages[0]
			_ = routeOK(t, f, ask)
			got := autoRead(t, mem, ask)
			if got.Lin.Recover || got.Lin.Turn != "new_ask" {
				t.Fatalf("new ask inherited recovery: %+v", got.Lin)
			}
			if engine == contract.RolloutAuto && (got.Auto == nil || got.Auto.Act != nil) {
				t.Fatalf("new ask inherited recovery tool activity: %+v", got.Auto)
			}
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000088"
			duplicate := routeOK(t, f, req)
			assertThinkingOff(t, duplicate, ordinals...)
			if duplicate.Reason != contract.ReasonLineageReset || duplicate.Model != nil {
				t.Fatalf("delayed continuation reused new ask: %+v", duplicate)
			}
		})
	}
}

func TestRecoveryContinuationKeepsProviderAcrossEngineSwitch(t *testing.T) {
	for _, allowAnchor := range []bool{true, false} {
		name := "saved provider eligible"
		if !allowAnchor {
			name = "saved provider unavailable"
		}
		t.Run(name, func(t *testing.T) {
			d, req, _ := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			c := &row.Given.Catalog.Value
			c.Rollout.Engine, c.RoutingEngine = contract.RolloutAuto, nil
			c.AliasDefaults["router/other"] = "route-other"
			d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
			mem := state.NewMemory(d.Now)
			d.Store = mem
			f := New(d, Options{})
			// A reset can carry prior Auto state into an opening repair even
			// when the repair itself must not create an engine marker.
			seed := req
			seed.AttemptID = round7Winner
			seed.Request.Messages = []contract.Message{
				{Role: "user", Content: []contract.Block{{Type: "text", Text: new("Different synthetic lineage.")}}},
				req.Request.Messages[0],
			}
			routeOK(t, f, seed)
			appendToolLoop(t, &req)
			routeOK(t, f, req)
			opening := autoRead(t, mem, req)
			if opening.Auto == nil || opening.Pin != nil || !opening.Lin.Recover || opening.Run.P != "mock-a" || opening.Pend[req.AttemptID].Seq == 0 {
				t.Fatalf("missing unsettled Auto repair: %+v", opening)
			}

			c.Rollout.Engine = contract.RolloutTable
			d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
			appendToolLoop(t, &req)
			req.AttemptID, req.RequestedModel = round7Continuation, "router/other"
			if !allowAnchor {
				req.AllowedModels = []string{"route-other"}
			}
			reply, err := New(d, Options{}).Route(t.Context(), req)
			if !allowAnchor {
				if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("unavailable saved provider served %+v: %v", reply, err)
				}
				return
			}
			if err != nil || value(reply.Model) != "route-small" || reply.Reason == contract.ReasonNewAsk {
				t.Fatalf("recovered continuation did not use its saved provider: %+v: %v", reply, err)
			}
			rec := autoRead(t, mem, req)
			if rec.Auto != nil || !rec.Lin.Recover || rec.Run.P != opening.Run.P || rec.Run.D != opening.Run.D {
				t.Fatalf("engine switch changed the recovery anchor: %+v", rec)
			}
		})
	}
}

// Stage a concurrent winner between the opening Begin and its first Commit.
type openingConflictStore struct {
	state.Store
	commits  int
	late     bool
	retained bool
}

func (s *openingConflictStore) Commit(ctx context.Context, key [32]byte, in state.CommitInput) (state.CommitResult, error) {
	s.commits++
	if s.commits == 1 {
		s.late = in.KeepLease
		winner := in
		winner.AttemptID = round7Winner
		if _, err := s.Store.Commit(ctx, key, winner); err != nil {
			return state.CommitResult{}, err
		}
	}
	result, err := s.Store.Commit(ctx, key, in)
	if s.commits == 1 {
		s.retained = result.RetainedLease
	}
	return result, err
}

func TestOpeningRecoveryRetriesCommitConflict(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		t.Run(string(engine), func(t *testing.T) {
			d, req, _ := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			row.Given.Catalog.Value.Rollout.Engine = engine
			row.Given.Catalog.Value.RoutingEngine = nil
			d.Catalogs = fixtureCatalog(t, row, `{"active":"ollama","deadlineMs":150,"timeoutMs":1500}`)
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			advice := *loadCase(t, "new-ask").Given.Classifier.Rating
			d.Raters = raterFunc(func(ctx context.Context, _ rating.Request) (contract.ClassifierRating, error) {
				select {
				case <-release:
					return advice, nil
				case <-ctx.Done():
					return contract.ClassifierRating{}, ctx.Err()
				}
			})
			store := &openingConflictStore{Store: state.NewMemory(d.Now)}
			d.Store = store
			appendToolLoop(t, &req)
			f := New(d, Options{})
			t.Cleanup(func() {
				unblock()
				if err := f.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
			reply := routeOK(t, f, req)
			assertThinkingOff(t, reply, 1, 3)
			rec := autoRead(t, store, req)
			if !store.late || store.retained || rec.Lease != nil {
				t.Fatalf("opening conflict must release the late classifier lease: late=%t retained=%t lease=%+v", store.late, store.retained, rec.Lease)
			}
			unblock()
			f.work.Wait()
			rec = autoRead(t, store, req)
			p := rec.Pend[req.AttemptID]
			if p.AutoRecovery != (engine == contract.RolloutAuto) || p.AutoShadow || store.commits != 2 || value(rec.N) != 2 || !rec.Lin.Recover || !p.PT || p.E != "" || p.P != "mock-a" || p.R != nil || rec.Rate != nil || rec.Pend[round7Winner].Seq != 1 ||
				reply.Reason != contract.ReasonConflictReused || reply.Model != nil || len(reply.History) != 1 {
				t.Fatalf("opening conflict did not stage and render the replay: reply=%+v record=%+v", reply, rec)
			}
		})
	}
}

func TestSavedFallbackOwnershipSurvivesCatalogReload(t *testing.T) {
	for _, served := range []string{"", "route-other", "route-big"} {
		t.Run("served="+served, func(t *testing.T) {
			d, req, _ := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			c := row.Given.Catalog.Value
			for alias, m := range c.Models {
				m.Provider, m.Domain = "mock-a", new(contract.CatalogName("mock-a"))
				c.Models[alias] = m
			}
			fb := c.Models["route-other"]
			fb.Efforts = c.Models["route-big"].Efforts
			fb.Extra["requiresOwnHistory"] = json.RawMessage(`true`)
			c.Models["route-other"] = fb
			c.Extra["fallbacks"] = json.RawMessage(`{"route-big":["route-other"]}`)
			c.Routes[contract.TierLow] = c.Routes[contract.TierHigh]
			now := fixedClock()
			d.Now = func() time.Time { return now }
			mem := state.NewMemory(d.Now)
			d.Store = mem
			d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
			req.RequestedModel = "router/pin-high"
			f := New(d, Options{})
			firstReq := req
			firstReq.Request.Messages = firstReq.Request.Messages[:1]
			first := routeOK(t, f, firstReq)
			if value(first.Model) != "route-big" || len(first.Fallbacks) != 1 || first.Fallbacks[0].Model != "route-other" {
				t.Fatalf("did not stage flagged fallback: %+v", first)
			}
			if served == "" {
				now = now.Add(11 * time.Minute)
			}

			// Move the primary group to a new provider and remove the fallback.
			delete(c.Models, "route-other")
			c.CandidateOrder = []contract.CatalogName{"route-small", "route-big"}
			row.Given.Catalog.Value = c
			delete(c.Extra, "fallbacks")
			for alias, m := range c.Models {
				m.Provider, m.Domain = "mock-b", new(contract.CatalogName("mock-b"))
				c.Models[alias] = m
			}
			d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
			f = New(d, Options{})
			if served != "" {
				// The surviving native ID must not replace the literal staged group.
				err := f.Outcome(t.Context(), contract.Outcome{Receipt: first.Receipt, Kind: contract.OutcomeSuccess,
					Served: &contract.Served{ModelGroup: served, ModelID: string(c.Models["route-big"].ID), APIBase: "http://127.0.0.1"},
					Usage:  &contract.Usage{Input: 20, Output: 4}})
				if err != nil {
					t.Fatal(err)
				}
			}
			wantOwn := served != "route-big"
			prior := autoRead(t, mem, req)
			if prior.Run.P != "mock-a" || value(prior.Run.Own) != wantOwn ||
				served != "" && (prior.Pin.P != "mock-a" || value(prior.Pin.Own) != wantOwn) {
				t.Fatalf("settlement relabeled recorded identity: run=%+v pin=%+v", prior.Run, prior.Pin)
			}
			if served != "" && prior.Vote.M != 1 {
				t.Fatalf("measured success for staged %s did not end fresh history: %+v", served, prior.Vote)
			}
			if len(prior.Cache) != 0 {
				t.Fatalf("removed or remapped group %q warmed a current route's cache: %v", served, prior.Cache)
			}
			appendToolLoop(t, &req)
			req.Request.Messages[len(req.Request.Messages)-1] = loadCase(t, "new-ask").Expect.Projection.Request.Messages[0]
			req.AttemptID = round7Continuation
			next := routeOK(t, f, req)
			if (next.Model == nil) != wantOwn {
				t.Fatalf("saved ownership=%v, got model %q", wantOwn, value(next.Model))
			}
		})
	}
}

func TestShadowRecoveryRecordsConfiguredProposal(t *testing.T) {
	d, req, _ := setup(t, "cross-provider-new-ask")
	row := loadCase(t, "cross-provider-new-ask")
	row.Given.Catalog.Value.Rollout.State = contract.RolloutShadow
	d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
	mem := state.NewMemory(d.Now)
	d.Store = mem
	sink := new(recordQueueStub)
	d.Records = sink
	appendToolLoop(t, &req)
	f := New(d, Options{})
	first := routeOK(t, f, req)
	autoSuccess(t, f, first, "route-small")
	if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-small"), time.Minute); err != nil {
		t.Fatal(err)
	}
	appendToolLoop(t, &req)
	req.AttemptID = round7Continuation
	reply := routeOK(t, f, req)
	assertThinkingOff(t, reply, 1, 3, 5)
	if reply.Model != nil || reply.Reason != contract.ReasonShadow {
		t.Fatalf("shadow applied its recovery proposal: %+v", reply)
	}
	rows := sink.Records()
	data, err := json.Marshal(rows[len(rows)-1])
	if err != nil || !strings.Contains(string(data), `"table":{"alias":"route-big","effort":"high"}`) ||
		!strings.Contains(string(data), `"selected":{"alias":"route-small","effort":null}`) {
		t.Fatalf("shadow must record its proposal and the repaired alias separately: %s, %v", data, err)
	}
}

func TestHeldRetryKeepsOriginalDeniedPair(t *testing.T) {
	for _, denied := range []bool{false, true} {
		name := "allowed"
		if denied {
			name = "denied"
		}
		t.Run(name, func(t *testing.T) {
			d, req, mem := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			c := row.Given.Catalog.Value
			c.AliasDefaults["router/pin-low"] = "route-small"
			m := c.Models["route-big"]
			m.Provider, m.Domain = "mock-c", new(contract.CatalogName("mock-c"))
			c.Models["route-big"] = m
			d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
			if denied {
				d.DeniedPairs = []policy.ProviderPair{{From: "mock-a", To: "mock-c"}}
			}
			req.RequestedModel = "router/pin-low"
			req.AllowedModels = []string{"router/pin-low", "route-other", "route-big"}
			f := New(d, Options{})
			if first := routeOK(t, f, req); value(first.Model) != "route-other" {
				t.Fatalf("first move did not stage mock-b: %+v", first)
			}
			if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-other"), time.Minute); err != nil {
				t.Fatal(err)
			}
			req.AttemptID = round7Continuation
			retry := routeOK(t, f, req)
			want := "route-big"
			if denied {
				want = ""
			}
			if value(retry.Model) != want || retry.Reason != contract.ReasonHold || autoRead(t, mem, req).Lin.Origin.P != "mock-a" {
				t.Fatalf("hold retry from mock-a: got %+v, want %q", retry, want)
			}
		})
	}
}

func TestDeniedPairUsesSavedRunAcrossReloadAndRetry(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		t.Run(string(engine), func(t *testing.T) {
			d, req, mem := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			c := row.Given.Catalog.Value
			c.Rollout.Engine = engine
			row.Given.Catalog.Value.RoutingEngine = nil
			c.AliasDefaults["router/pin-low"] = "route-small"
			d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
			d.DeniedPairs = []policy.ProviderPair{{From: "mock-b", To: "mock-a"}}
			d.Cost = func(policy.CostInput) policy.CostEstimate { return policy.CostEstimate{} }
			// Use the run-only record left after a move to mock-b and pending expiry.
			prior := autoRead(t, mem, req)
			prior.Run = &contract.DomainRun{M: "route-other", D: "mock-b", P: "mock-b", Own: new(false), E: "medium"}
			// Emulate pending expiry; retain only the staged identity. The reload
			// remaps its group to the provider that the original run denied.
			prior.Pin, prior.Pend = nil, nil
			mem.Put(scopeOf(req), prior, time.Hour)
			m := c.Models["route-other"]
			m.Provider = "mock-a"
			c.Models["route-other"] = m
			d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
			appendToolLoop(t, &req)
			req.Request.Messages[len(req.Request.Messages)-1] = loadCase(t, "new-ask").Expect.Projection.Request.Messages[0]
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000051"
			req.RequestedModel = "router/pin-high"
			f := New(d, Options{})
			for _, id := range []string{req.AttemptID, round7Continuation, round7Winner} {
				if id == round7Winner {
					// Change engines after the first decision staged mock-a.
					// Engine-local state resets, but the move origin stays mock-b.
					next := contract.RolloutAuto
					if engine == next {
						next = contract.RolloutTable
					}
					c.Rollout.Engine = next
					d.Catalogs = fixtureCatalog(t, row, `{"active":null}`)
					f = New(d, Options{})
				}
				req.AttemptID = id
				reply := routeOK(t, f, req)
				if reply.Model != nil {
					t.Fatalf("route bypassed denied original provider: %+v", reply)
				}
				if got := autoRead(t, mem, req).Lin.Origin; got == nil || got.P != "mock-b" {
					t.Fatalf("origin = %+v, want original mock-b", got)
				}
			}
		})
	}
}
