package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func TestThinkingUsesOrdinalProvenance(t *testing.T) {
	d, _, _ := setup(t, "cross-provider-new-ask")
	c, _ := d.Catalogs.Get(tenant)
	b := contract.CatalogName("mock-b")
	view := protocol.TurnView{Messages: make([]protocol.Message, 35)}
	for _, i := range []int{1, 2, 34} {
		view.Messages[i] = protocol.Message{Ordinal: i, Role: "assistant", Parts: []protocol.Part{{Kind: protocol.KindThinking}, {Kind: protocol.KindText, Text: "output"}}}
	}
	prov := func(i int, provider string) contract.Provenance {
		return contract.Provenance{Ordinal: uint64(i), Provider: provider, Domain: provider, Fingerprint: protocol.Fingerprint(view.Messages[i])} // #nosec G115 -- The fixture supplies only indexes into view.Messages.
	}
	pinA := &contract.Pin{M: "route-small", D: "mock-a", P: "mock-a", Own: new(false)}
	pinB := &contract.Pin{M: "route-other", D: "mock-b", P: "mock-b", Own: new(false)}
	onMove := foreignThinking(view, state.Record{Pin: pinA, Run: &contract.DomainRun{D: "mock-a", P: "mock-a", Own: new(false), O: 1}, Prov: []contract.Provenance{prov(1, "mock-a")}}, b)
	if !reflect.DeepEqual(onMove, []int{1, 2, 34}) {
		t.Errorf("move strips %v", onMove)
	}
	mixed := state.Record{Pin: pinB, Run: &contract.DomainRun{D: "mock-b", P: "mock-b", Own: new(false), O: 3}, Prov: []contract.Provenance{prov(1, "mock-a"), prov(3, "mock-b")}}
	after := foreignThinking(view, mixed, b)
	if !reflect.DeepEqual(after, []int{1, 2}) {
		t.Errorf("settled move strips %v; unsettled B reply must survive", after)
	}
	for i := 4; i <= 34; i++ {
		mixed.Prov = append(mixed.Prov, prov(i, "mock-b"))
	}
	mixed.Prov = mixed.Prov[1:]
	evicted := foreignThinking(view, mixed, b)
	_, beforeOps, e1 := protocol.Ops(view, protocol.Decision{Model: new("route-other"), Effort: "medium", StripThinking: after}, effortMaps{c})
	_, afterOps, e2 := protocol.Ops(view, protocol.Decision{Model: new("route-other"), Effort: "medium", StripThinking: evicted}, effortMaps{c})
	beforeBytes, _ := json.Marshal(beforeOps)
	afterBytes, _ := json.Marshal(afterOps)
	if e1 != nil || e2 != nil || !bytes.Equal(afterBytes, beforeBytes) || !reflect.DeepEqual(evicted, []int{1, 2}) {
		t.Fatalf("history changed after eviction: %v → %v (%v, %v)", after, evicted, e1, e2)
	}
}

func TestKeywordUsesAdviceAndBusyLeaseFallback(t *testing.T) {
	for _, name := range []string{"scoped", "stateless", "busy"} {
		t.Run(name, func(t *testing.T) {
			d, req, mem := setup(t, "new-ask")
			row := loadCase(t, "hold-ordered")
			m := row.Given.Catalog.Value.Models["route-big"]
			m.Efforts[contract.EffortMax] = json.RawMessage(`{"/thinking":{"type":"adaptive"},"/output_config/effort":"max"}`)
			row.Given.Catalog.Value.Models["route-big"] = m
			d.Catalogs = fixtureCatalog(t, row)
			req.AllowedModels = append(req.AllowedModels, "route-tiny")
			req.Request.Messages[len(req.Request.Messages)-1].Content[0].Text = new("morethink Now list the examples.")
			if name == "stateless" {
				req.Identity.Session = nil
			}
			if name == "busy" {
				mem.Put(scopeOf(req), state.Record{Lease: &contract.Lease{A: "other", Exp: uint64(fixedClock().Add(time.Minute).UnixMilli())}}, time.Hour)
			}
			var calls atomic.Int32
			d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
				calls.Add(1)
				return contract.ClassifierRating{Tier: contract.TierHigh, Act: contract.ActivityDocs, Conf: 1, P: contract.TierProbabilities{High: 1}}, nil
			})
			f := New(d, Options{})
			rep, err := f.Route(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if err = f.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			wantModel, wantEffort, wantCalls := "route-big", `"max"`, int32(1)
			if name == "busy" {
				wantModel, wantEffort, wantCalls = "route-tiny", `"low"`, 0
			}
			var effort string
			for _, p := range rep.Patch {
				if p.Path == contract.PathOutputConfigEffort {
					effort = string(p.Value)
				}
			}
			if value(rep.Model) != wantModel || effort != wantEffort || calls.Load() != wantCalls || len(rep.History) != 1 || value(rep.History[0].Keyword) != "morethink" {
				t.Fatalf("reason %s model %s effort %s history %+v calls %d; want model %s effort %s calls %d", rep.Reason, value(rep.Model), effort, rep.History, calls.Load(), wantModel, wantEffort, wantCalls)
			}
		})
	}
}

func TestStatelessToolLoopKeepsAlias(t *testing.T) {
	d, req, _ := setup(t, "continuation")
	req.Identity.Session = nil
	var calls atomic.Int32
	d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		calls.Add(1)
		return contract.ClassifierRating{Tier: contract.TierHigh, Act: contract.ActivityDocs, Conf: 1, P: contract.TierProbabilities{High: 1}}, nil
	})
	rep, err := New(d, Options{}).Route(t.Context(), req)
	if err != nil || rep.Reason != contract.ReasonNoScope || rep.Model != nil || len(rep.Patch)+len(rep.History)+len(rep.Fallbacks) != 0 || calls.Load() != 0 {
		t.Fatalf("stateless tool loop did not keep alias: %+v, %v; calls %d", rep, err, calls.Load())
	}
}

type slowCommitStore struct {
	state.Store
	delay     time.Duration
	started   time.Time
	committed bool
}

func (s *slowCommitStore) Commit(ctx context.Context, key [32]byte, in state.CommitInput) (state.CommitResult, error) {
	s.started = time.Now()
	timer := time.NewTimer(s.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return state.CommitResult{}, ctx.Err()
	case <-timer.C:
		result, err := s.Store.Commit(ctx, key, in)
		s.committed = err == nil && !result.Conflict
		return result, err
	}
}

func TestClassifierWaitLeavesRoomForReply(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		name := "stateless"
		if scoped {
			name = "scoped"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, req, _ := setup(t, "new-ask")
				if !scoped {
					req.Identity.Session = nil
				}
				d.Catalogs = fixtureCatalog(t, loadCase(t, "new-ask"), `{"active":"ollama","timeoutMs":120,"deadlineMs":200}`)
				d.Raters = raterFunc(func(ctx context.Context, _ rating.Request) (contract.ClassifierRating, error) {
					<-ctx.Done()
					return contract.ClassifierRating{}, ctx.Err()
				})
				const budget = 75 * time.Millisecond
				store := &slowCommitStore{Store: d.Store, delay: 8 * time.Millisecond}
				d.Store = store
				f := New(d, Options{Budget: budget, StoreTimeout: 10 * time.Millisecond})
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
					defer cancel()
					if err := f.Close(ctx); err != nil {
						t.Error(err)
					}
				})
				start := time.Now()
				rep, err := f.Route(t.Context(), req)
				if err != nil || rep.Receipt == "" {
					t.Fatalf("slow classifier dropped receipt: %v", err)
				}
				if scoped {
					if !store.committed {
						t.Fatal("classifier wait left too little time to commit the scoped decision")
					}
					// The 75 ms budget leaves two 5 ms reply margins and two 10 ms store slots.
					if wait := store.started.Sub(start); wait != 45*time.Millisecond {
						t.Errorf("classifier waited %v before commit, want 45ms", wait)
					}
				}
				if elapsed := time.Since(start); elapsed <= 0 || elapsed >= budget {
					t.Errorf("route took %v; want a classifier wait that leaves room within %v", elapsed, budget)
				}
			})
		})
	}
}

type hangingTransport struct{ calls atomic.Int32 }

func (h *hangingTransport) Do(req *http.Request) (*http.Response, error) {
	h.calls.Add(1)
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestFlowTimeoutsOpenClassifierBreaker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, req, _ := setup(t, "new-ask")
		transport := new(hangingTransport)
		base := NewRaters(rating.Deps{HTTP: transport, Now: fixedClock})
		d.Raters = base
		d.Catalogs = fixtureCatalog(t, loadCase(t, "new-ask"), `{"active":"ollama","timeoutMs":20,"deadlineMs":100}`)
		sink := new(recordQueueStub)
		d.Records = sink
		f := New(d, Options{})
		for i := range 6 {
			req.Identity.Session = new(string(rune('a' + i)))
			rep, err := f.Route(t.Context(), req)
			if err != nil || rep.Receipt == "" {
				t.Fatalf("route %d: %v", i, err)
			}
		}
		if err := f.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if calls := transport.calls.Load(); calls != 5 {
			t.Fatalf("transport calls %d, want five before breaker opens", calls)
		}
		rows := sink.Records()
		if len(rows) != 6 {
			t.Fatalf("got %d decision rows", len(rows))
		}
		for i, row := range rows {
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var decision records.Decision
			if err = json.Unmarshal(raw, &decision); err != nil {
				t.Fatal(err)
			}
			want := records.ClassifierTimeout
			if i == 5 {
				want = records.ClassifierBreakerOpen
			}
			if decision.Classifier == nil || decision.Classifier.Outcome != want {
				t.Errorf("row %d: classifier %+v, want %s", i, decision.Classifier, want)
			}
		}
	})
}

func TestStateSubsetPreservesUint64(t *testing.T) {
	want := map[string]uint64{"n": 9007199254740993}
	if err := matchStateSubset(want, map[string]uint64{"n": 9007199254740992}); err == nil {
		t.Fatal("unequal sequence numbers matched")
	}
	if err := matchStateSubset(want, json.RawMessage(`{"n":9007199254740993,"other":1}`)); err != nil {
		t.Fatal(err)
	}
}
