package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

const (
	attemptID  = "018bcfe5-6800-7000-8000-000000000000"
	decisionID = "018bcfe5-6800-7000-8000-000000000003"
	tenant     = "tenant-test"
	testKey    = "test-key-not-secret"
)

func fixedClock() time.Time    { return time.UnixMilli(1700000000000) }
func fixedID() (string, error) { return decisionID, nil }

type raterFunc func(context.Context, rating.Request) (contract.ClassifierRating, error)

func (r raterFunc) Rate(ctx context.Context, req rating.Request) (contract.ClassifierRating, error) {
	return r(ctx, req)
}
func (r raterFunc) Client(string, catalog.ClientConfig) rating.Client { return r }

func loadCase(t testing.TB, name string) fixture.RouteCase {
	t.Helper()
	row, err := fixture.LoadAs[fixture.RouteCase](t.Context(), "route/"+name+".json")
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func fixtureCatalog(t testing.TB, row fixture.RouteCase, classifier ...string) *catalog.Holder {
	t.Helper()
	var b []byte
	var err error
	if p := row.Given.Catalog.Path; p != nil {
		root, e := fixture.Root(t.Context())
		if e != nil {
			t.Fatal(e)
		}
		b, err = os.ReadFile(filepath.Join(root, "fixtures/route", *p)) // #nosec G304 -- The test harness supplies this fixture path.
	} else {
		b, err = json.Marshal(row.Given.Catalog.Value)
	}
	if err != nil {
		t.Fatal(err)
	}
	// Shared fixtures describe stub advice independently of classifier config.
	var cfg map[string]json.RawMessage
	if err = json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["classifier"] = json.RawMessage(`{"active":"ollama","timeoutMs":1500}`)
	if len(classifier) != 0 {
		cfg["classifier"] = json.RawMessage(classifier[0])
	}
	if b, err = json.Marshal(cfg); err != nil {
		t.Fatal(err)
	}
	h := catalog.NewHolder()
	if err = h.Update(tenant, b); err != nil {
		t.Fatal(err)
	}
	return h
}

func scopeOf(req contract.RouteRequest) [32]byte {
	i := req.Identity
	hash, _ := state.ScopeHash(i.Tenant, i.Group, i.Principal, value(i.Session), i.Child)
	return hash
}

type competingStore struct {
	*state.Memory
	winner state.Record
}

func (s competingStore) Commit(ctx context.Context, k [32]byte, in state.CommitInput) (state.CommitResult, error) {
	current, ok, err := s.Read(ctx, k)
	if err != nil || !ok {
		return state.CommitResult{}, fmt.Errorf("missing competing record: %w", err)
	}
	// The fixture specifies changed top-level fields, not a replacement record.
	a, _ := json.Marshal(current)
	b, _ := json.Marshal(s.winner)
	var fields, changes map[string]json.RawMessage
	if err = json.Unmarshal(a, &fields); err != nil {
		return state.CommitResult{}, err
	}
	if err = json.Unmarshal(b, &changes); err != nil {
		return state.CommitResult{}, err
	}
	for k, v := range changes {
		fields[k] = v
	}
	// The competing success released its lease.
	delete(fields, "lease")
	merged, err := json.Marshal(fields)
	if err != nil {
		return state.CommitResult{}, err
	}
	winner, err := state.DecodeRecord(merged)
	if err != nil {
		return state.CommitResult{}, err
	}
	s.Put(k, winner, in.ScopeTTL)
	return s.Memory.Commit(ctx, k, in)
}

func TestRouteFixtures(t *testing.T) {
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "fixtures/route/*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("route fixtures: %v", err)
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		t.Run(name, func(t *testing.T) {
			row := loadCase(t, name)
			if row.Expect.Projection == nil {
				t.Skip("adapter bypass")
			}
			if value(row.Given.ReplyStub) || row.Expect.Reply == nil || row.Expect.Reply.Decision == nil {
				t.Skip("adapter reply stub or HTTP boundary")
			}
			h := fixtureCatalog(t, row)
			c, _ := h.Get(tenant)
			synctest.Test(t, func(t *testing.T) {
				now := fixedClock()
				if row.Given.NowMS != nil {
					now = time.UnixMilli(*row.Given.NowMS)
				}
				clock := func() time.Time { return now }
				memory := state.NewMemory(clock)
				req := *row.Expect.Projection
				if req.AttemptID == "<uuid7>" {
					req.AttemptID = attemptID
				}
				scope := scopeOf(req)
				if row.Given.State != nil {
					memory.Put(scope, *row.Given.State, c.State().ScopeTTL)
				}
				var st state.Store = memory
				if row.Given.CommitConflict != nil {
					st = competingStore{memory, *row.Given.CommitConflict}
				}
				if len(row.Given.Holds) > 0 {
					var holds struct{ Model, Account []string }
					if err := json.Unmarshal(row.Given.Holds, &holds); err != nil {
						t.Fatal(err)
					}
					for _, m := range holds.Model {
						if model, ok := c.Model(contract.CatalogName(m)); ok {
							m = string(model.GatewayModel)
						}
						if err := st.SetHold(t.Context(), state.ModelHoldKey(tenant, m), time.Minute); err != nil {
							t.Fatal(err)
						}
					}
					for _, a := range holds.Account {
						if err := st.SetHold(t.Context(), state.AccountHoldKey(tenant, a), time.Minute); err != nil {
							t.Fatal(err)
						}
					}
				}
				release := make(chan struct{})
				asks := make(chan string, 1)
				d := Deps{Catalogs: h, Store: st, Now: clock, NewID: fixedID, Receipt: receipt.New([]byte(testKey), nil)}
				d.Raters = raterFunc(func(ctx context.Context, r rating.Request) (contract.ClassifierRating, error) {
					asks <- r.CurrentRequest
					if row.Given.Classifier.Rating != nil {
						return *row.Given.Classifier.Rating, nil
					}
					if row.Given.Classifier.Failure == "timeout" {
						select {
						case <-release:
						case <-ctx.Done():
						}
						return contract.ClassifierRating{}, context.DeadlineExceeded
					}
					return contract.ClassifierRating{}, errors.New("no fixture rating")
				})
				if m := row.Given.MoveCost; m != nil {
					if m.DeniedPair {
						d.DeniedPairs = []policy.ProviderPair{{From: "mock-a", To: "mock-b"}}
					}
					d.Cost = func(policy.CostInput) policy.CostEstimate {
						return policy.CostEstimate{Known: true, Stay: policy.Arm{Known: true, HorizonUSD: m.Stay, FirstUSD: m.FirstStay}, Move: policy.Arm{Known: true, HorizonUSD: m.Move, FirstUSD: m.FirstMove}}
					}
				}
				f := New(d, Options{})
				t.Cleanup(func() {
					close(release)
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					defer cancel()
					if e := f.Close(ctx); e != nil {
						t.Error(e)
					}
				})
				got, err := f.Route(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				if err = fixture.Match(row.Expect.Reply.Decision, got); err != nil {
					t.Error(err)
				}
				if p := row.Expect.ClassifierPrompt.Value; p != nil {
					select {
					case got := <-asks:
						if got != *p {
							t.Errorf("classifier prompt = %q; want %q", got, *p)
						}
					default:
						t.Error("classifier was not called")
					}
				}
				if row.Expect.ClassifierPrompt.Present && row.Expect.ClassifierPrompt.Value == nil {
					if err := f.Close(t.Context()); err != nil {
						t.Fatal(err)
					}
					if len(asks) != 0 {
						t.Error("classifier was called")
					}
				}
				if want := row.Expect.StateAfter; want != nil {
					got, ok, err := st.Read(t.Context(), scope)
					if err != nil || !ok {
						t.Fatalf("read state: %v %v", ok, err)
					}
					requireSubset(t, want, got)
				}
			})
		})
	}
}

func requireSubset(t *testing.T, want, got any) {
	t.Helper()
	if err := matchStateSubset(want, got); err != nil {
		t.Error(err)
	}
}

func matchStateSubset(want, got any) error {
	decode := func(x any) (map[string]any, error) {
		raw, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		var decoded map[string]any
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		err = d.Decode(&decoded)
		return decoded, err
	}
	expected, err := decode(want)
	if err != nil {
		return err
	}
	actual, err := decode(got)
	if err != nil {
		return err
	}
	subset := make(map[string]any, len(expected))
	for k := range expected {
		if v, ok := actual[k]; ok {
			subset[k] = v
		}
	}
	return fixture.Match(expected, subset)
}

func BenchmarkRouteMemory(b *testing.B) {
	b.Run("table", func(b *testing.B) { benchmarkRouteMemory(b, "new-ask") })
	b.Run("auto", func(b *testing.B) { benchmarkRouteMemory(b, "cost-unknown") })
}

func benchmarkRouteMemory(b *testing.B, name string) {
	row := loadCase(b, name)
	h := fixtureCatalog(b, row)
	f := New(Deps{Catalogs: h, Store: state.NewMemory(fixedClock), Now: fixedClock, Raters: raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		return *row.Given.Classifier.Rating, nil
	}), Receipt: receipt.New([]byte(testKey), nil)}, Options{})
	req := *row.Expect.Projection
	durations := make([]time.Duration, b.N)
	b.ResetTimer()
	for i := range b.N {
		req.AttemptID = fmt.Sprintf("018bcfe5-6800-7000-8000-%012x", i)
		// Measure the full new-ask path with a fresh scope and stub advice.
		req.Identity.Session = new(req.AttemptID)
		start := time.Now()
		_, err := f.Route(b.Context(), req)
		durations[i] = time.Since(start)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	reportP99(b, durations)
}

func reportP99(b *testing.B, durations []time.Duration) {
	slices.Sort(durations)
	b.ReportMetric(float64(durations[(len(durations)*99+99)/100-1].Nanoseconds()), "p99-ns/op")
}
