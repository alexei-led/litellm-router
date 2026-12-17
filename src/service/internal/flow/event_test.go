package flow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func setup(t *testing.T, name string) (Deps, contract.RouteRequest, *state.Memory) {
	t.Helper()
	row := loadCase(t, name)
	memory := state.NewMemory(fixedClock)
	req := *row.Expect.Projection
	if req.AttemptID == "<uuid7>" {
		req.AttemptID = attemptID
	}
	if row.Given.State != nil {
		memory.Put(scopeOf(req), *row.Given.State, time.Hour)
	}
	d := Deps{Catalogs: fixtureCatalog(t, row), Store: memory, Receipt: receipt.New([]byte(testKey), nil), Now: fixedClock, NewID: fixedID}
	return d, req, memory
}

func TestEventModelLookupPrecedence(t *testing.T) {
	d, req, _ := setup(t, "new-ask")
	c, ok := d.Catalogs.Get(req.Identity.Tenant)
	if !ok {
		t.Fatal("fixture catalog is absent")
	}
	_, big, ok := modelForGroup(c, "route-big")
	if !ok || big.ID == "" {
		t.Fatal("fixture catalog has no route-big model ID")
	}
	for _, tc := range []struct {
		group string
		want  contract.CatalogName
	}{
		{"router/auto", "route-small"}, // Resolved alias wins over the other model's ID.
		{"route-small", "route-small"}, // Literal group wins over the other model's ID.
		{"removed-group", "route-big"}, // ID is a fallback for an unknown group.
	} {
		if got := eventModel(c, tc.group, string(big.ID)).GatewayModel; got != tc.want {
			t.Errorf("eventModel(%q, %q) group = %q, want %q", tc.group, big.ID, got, tc.want)
		}
	}
}

func TestOutcomeSettlesLiteralFallbackOnPassthrough(t *testing.T) {
	d, req, store := setup(t, "new-ask")
	row := loadCase(t, "new-ask")
	row.Given.Catalog.Path = nil
	row.Given.Catalog.Value.Rollout = &contract.Rollout{Engine: contract.RolloutTable, State: contract.RolloutShadow}
	row.Given.Catalog.Value.RoutingEngine = nil
	row.Given.Catalog.Value.AliasDefaults["gateway/auto"] = "route-small"
	bigModel := row.Given.Catalog.Value.Models["route-big"]
	bigModel.Extra["cache"] = json.RawMessage(`{"mode":"automatic","effortScope":"shared"}`)
	row.Given.Catalog.Value.Models["route-big"] = bigModel
	d.Catalogs = fixtureCatalog(t, row)
	req.RequestedModel = "gateway/auto"
	f := New(d, Options{})
	reply, err := f.Route(t.Context(), req)
	if err != nil || reply.Model != nil || reply.Reason != contract.ReasonShadow {
		t.Fatalf("want shadow passthrough, got %+v, %v", reply, err)
	}
	out := contract.Outcome{
		Receipt: reply.Receipt,
		Kind:    contract.OutcomeSuccess,
		Served:  &contract.Served{ModelGroup: "route-big", ModelID: "deployment-test", APIBase: "http://127.0.0.1"},
		Usage:   &contract.Usage{Input: 20, Output: 4},
	}
	if err := f.Outcome(t.Context(), out); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := store.Read(t.Context(), scopeOf(req))
	if err != nil || !ok || rec.Pin == nil || rec.Pin.M != "route-big" {
		t.Fatalf("want pin to the served fallback group, got %+v, %v", rec.Pin, err)
	}
	c, _ := d.Catalogs.Get(req.Identity.Tenant)
	_, big, _ := modelForGroup(c, "route-big")
	if rec.Pin.D != string(big.Domain) || rec.Pin.D == "" {
		t.Fatalf("want fallback domain %q, got %q", big.Domain, rec.Pin.D)
	}
	key := policy.CacheIdentity(big, "", contract.EffortNone, c.CacheFor("route-big"))
	if observed, found := rec.Cache[key]; !found || observed.In != 20 || observed.Out != 4 {
		t.Fatalf("want measured fallback usage at %q, got %+v", key, rec.Cache)
	}
}

func TestOutcomeAttributionAndDedup(t *testing.T) {
	for _, name := range []string{"new-ask", "no-scope"} {
		t.Run(name, func(t *testing.T) {
			d, req, store := setup(t, name)
			sink := new(recordQueueStub)
			d.Records = sink
			f := New(d, Options{})
			rep, err := f.Route(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			out := contract.Outcome{Receipt: rep.Receipt, Kind: contract.OutcomeSuccess, Served: &contract.Served{ModelGroup: "route-big", ModelID: "deployment-test", APIBase: "http://127.0.0.1"}, Usage: &contract.Usage{Input: 20, Output: 4}}
			// The receiving replica need not have seen the route.
			other := New(d, Options{})
			if err = other.Outcome(t.Context(), out); err != nil {
				t.Fatal(err)
			}
			out.Kind = contract.OutcomeApplyRejected
			if err = other.Outcome(t.Context(), out); err != nil {
				t.Fatal(err)
			}
			if n := other.Counters()["event_duplicate"]; n != 1 {
				t.Errorf("duplicate counter %d", n)
			}
			rec, ok, err := store.Read(t.Context(), scopeOf(req))
			if err != nil {
				t.Fatal(err)
			}
			if name == "new-ask" {
				if !ok || rec.Pin == nil || rec.Pin.M != "route-big" || rec.Vote.M != 1 || len(rec.Pend) != 0 || len(rec.Cache) != 1 {
					t.Fatalf("state did not follow served route: %+v", rec)
				}
				if rep.Model != nil || rec.Pin.E != "none" || len(rec.Output) != 0 {
					t.Fatalf("expected unknown-effort passthrough without output sample: reply=%+v state=%+v", rep, rec)
				}
			} else if ok {
				t.Error("stateless outcome created scope state")
			}
			rows := sink.Records()
			if len(rows) != 2 {
				t.Fatalf("want one decision and outcome, got %d", len(rows))
			}
			raw, err := json.Marshal(rows[1])
			if err != nil {
				t.Fatal(err)
			}
			var event records.Outcome
			if err = json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if string(event.DecisionID) != decisionID || string(event.AttemptID) != req.AttemptID || string(event.Tenant) != tenant || event.Duplicate {
				t.Fatalf("outcome claims: %s", raw)
			}
		})
	}
}

func TestOutcomeTiming(t *testing.T) {
	d, req, _ := setup(t, "new-ask")
	var events []string
	d.Timing = func(kind, attempt string, at time.Time) {
		if attempt != req.AttemptID || !at.Equal(fixedClock()) {
			t.Errorf("%s: attempt=%q at=%v", kind, attempt, at)
		}
		events = append(events, kind)
	}
	f := New(d, Options{})
	reply, err := f.Route(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	event := contract.Outcome{Receipt: reply.Receipt, Kind: contract.OutcomeSuccess, Served: &contract.Served{ModelGroup: "route-big", ModelID: "deployment-test", APIBase: "http://127.0.0.1"}}
	if err := f.Outcome(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(events, []string{"route_arrival", "outcome_arrival", "settle_return"}) {
		t.Fatalf("timing events: %v", events)
	}
}

func TestEventDedupIsTenantScoped(t *testing.T) {
	d, _, _ := setup(t, "no-scope")
	f := New(d, Options{})
	for _, tenant := range []string{"tenant-a", "tenant-b"} {
		token, err := d.Receipt.Sign(receipt.Claims{Tenant: tenant, AttemptID: attemptID, DecisionID: decisionID})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Outcome(t.Context(), contract.Outcome{Receipt: token, Kind: contract.OutcomeApplyRejected}); err != nil {
			t.Fatal(err)
		}
		if err := f.Attempt(t.Context(), contract.Attempt{Receipt: token, ModelGroup: "route-big", ModelID: "test-deployment"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.Counters()["event_duplicate"]; got != 0 {
		t.Fatalf("events from different tenants treated as duplicates: %d", got)
	}
}

func TestAttemptHolds(t *testing.T) {
	for _, tc := range []struct {
		class string
		ttl   time.Duration
	}{
		{"rate_limit", 5 * time.Minute}, {"overload", 5 * time.Minute}, {"server", 2 * time.Minute}, {"not_found", time.Hour},
		{"authentication", 0}, {"permission_denied", 0}, {"invalid_request", 0}, {"unknown", 0}, {"", 0},
	} {
		t.Run(tc.class, func(t *testing.T) {
			d, req, mem := setup(t, "new-ask")
			row := loadCase(t, "new-ask")
			m := row.Given.Catalog.Value.Models["route-small"]
			m.Account = new(contract.CatalogName("acct"))
			m.GatewayModel = "gw-small"
			row.Given.Catalog.Value.Models["route-small"] = m
			fallback := row.Given.Catalog.Value.Models["route-big"]
			fallback.Account = new(contract.CatalogName("acct-fallback"))
			row.Given.Catalog.Value.Models["route-big"] = fallback
			row.Given.Catalog.Value.AliasDefaults["router/auto"] = "gw-small"
			row.Given.Catalog.Path = nil
			d.Catalogs = fixtureCatalog(t, row)
			f := New(d, Options{})
			rep, err := f.Route(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			e := contract.Attempt{Receipt: rep.Receipt, ModelGroup: "router/auto", ModelID: "deployment-test", ErrorClass: new(tc.class)}
			if err = f.Attempt(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			if err = f.Attempt(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			key, acct := state.ModelHoldKey(tenant, "gw-small"), state.AccountHoldKey(tenant, "acct")
			got, err := mem.Holds(t.Context(), []string{key, acct, state.ModelHoldKey(tenant, "route-small")})
			if err != nil {
				t.Fatal(err)
			}
			if got[key] != tc.ttl || got[acct] != tc.ttl || got[state.ModelHoldKey(tenant, "route-small")] != 0 {
				t.Errorf("hold keys/TTLs: %v", got)
			}
			// Changing only the depth must make this a distinct event.
			e.FallbackDepth = new(1)
			if err = f.Attempt(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			if n := f.Counters()["event_duplicate"]; n != 1 {
				t.Errorf("got %d duplicates, want one", n)
			}
			e.ModelGroup, e.ModelID = "route-big", "fallback-deployment"
			if err = f.Attempt(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			fallbackKey := state.ModelHoldKey(tenant, "route-big")
			fallbackAccount := state.AccountHoldKey(tenant, "acct-fallback")
			got, err = mem.Holds(t.Context(), []string{fallbackKey, fallbackAccount})
			if err != nil || got[fallbackKey] != tc.ttl || got[fallbackAccount] != tc.ttl {
				t.Fatalf("fallback hold keys/TTLs: %v, %v", got, err)
			}
			if tc.ttl > 0 {
				e.Receipt = "invalid"
				if err = f.Attempt(t.Context(), e); !errors.Is(err, ErrBadSignature) {
					t.Fatalf("bad receipt: %v", err)
				}
				// A fresh ask sees the same hold even though its policy operates on aliases.
				req.AllowedModels = []string{"gw-small"}
				req.Identity.Session = new("other")
				req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
				f.deps.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
					return *row.Given.Classifier.Rating, nil
				})
				if rep, err = f.Route(t.Context(), req); err != nil || rep.Reason != contract.ReasonHold || rep.Model != nil {
					t.Errorf("hold not used by policy: %s %v", rep.Reason, err)
				}
			}
		})
	}
}

type failedStore struct {
	state.Store
	claim, settle, hold, read, begin, commit, rate, holds bool
}

var errStore = errors.New("synthetic store fault")

func (s failedStore) Claim(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if s.claim {
		return false, errStore
	}
	return s.Store.Claim(ctx, key, ttl)
}
func (s failedStore) Settle(ctx context.Context, k [32]byte, in state.SettleInput) (state.SettleResult, error) {
	if s.settle {
		return state.SettleResult{}, errStore
	}
	return s.Store.Settle(ctx, k, in)
}
func (s failedStore) SetHold(ctx context.Context, key string, ttl time.Duration) error {
	if s.hold {
		return errStore
	}
	return s.Store.SetHold(ctx, key, ttl)
}
func (s failedStore) Read(ctx context.Context, k [32]byte) (state.Record, bool, error) {
	if s.read {
		return state.Record{}, false, errStore
	}
	return s.Store.Read(ctx, k)
}
func (s failedStore) Begin(ctx context.Context, k [32]byte, in state.BeginInput) (state.BeginResult, error) {
	if s.begin {
		return state.BeginResult{}, errStore
	}
	return s.Store.Begin(ctx, k, in)
}
func (s failedStore) Commit(ctx context.Context, k [32]byte, in state.CommitInput) (state.CommitResult, error) {
	if s.commit {
		return state.CommitResult{}, errStore
	}
	return s.Store.Commit(ctx, k, in)
}
func (s failedStore) Rate(ctx context.Context, k [32]byte, in state.RateInput) (state.RateResult, error) {
	if s.rate {
		return state.RateResult{}, errStore
	}
	return s.Store.Rate(ctx, k, in)
}
func (s failedStore) Holds(ctx context.Context, keys []string) (map[string]time.Duration, error) {
	if s.holds {
		return nil, errStore
	}
	return s.Store.Holds(ctx, keys)
}

func TestUnavailableEvents(t *testing.T) {
	for _, name := range []string{"new-ask", "no-scope"} {
		t.Run(name, func(t *testing.T) {
			d, req, mem := setup(t, name)
			rep, err := New(d, Options{}).Route(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			unavailable := New(Deps{Catalogs: d.Catalogs, Receipt: d.Receipt, Store: failedStore{Store: mem, claim: true}}, Options{})
			out := contract.Outcome{Receipt: rep.Receipt, Kind: contract.OutcomeFailure}
			hop := contract.Attempt{Receipt: rep.Receipt, ModelGroup: "route-small", ModelID: "deployment", ErrorClass: new("server")}
			var want error
			if req.Identity.Session != nil {
				want = ErrUnavailable
			}
			if err = unavailable.Outcome(t.Context(), out); !errors.Is(err, want) {
				t.Errorf("outcome: %v", err)
			}
			if err = unavailable.Attempt(t.Context(), hop); !errors.Is(err, want) {
				t.Errorf("attempt: %v", err)
			}
			out.Receipt = "invalid"
			if err = unavailable.Outcome(t.Context(), out); !errors.Is(err, ErrBadSignature) {
				t.Errorf("receipt must fail before store: %v", err)
			}
			hop.Receipt = "invalid"
			hop.FallbackDepth = new(2)
			if err = unavailable.Attempt(t.Context(), hop); !errors.Is(err, ErrInvalidRequest) {
				t.Errorf("shape must fail before receipt: %v", err)
			}
			hop.FallbackDepth = nil
			hop.Receipt = rep.Receipt
			out.Receipt = rep.Receipt
			out.Kind = "invalid"
			if err = unavailable.Outcome(t.Context(), out); !errors.Is(err, ErrInvalidRequest) {
				t.Errorf("invalid outcome shape: %v", err)
			}
			out.Kind = contract.OutcomeSuccess
			out.Served = &contract.Served{ModelGroup: "route-small", ModelID: "deployment"}
			lost := New(Deps{Catalogs: d.Catalogs, Receipt: d.Receipt, Store: failedStore{Store: mem, read: true, hold: true, settle: true}}, Options{})
			if err = lost.Outcome(t.Context(), out); err != nil {
				t.Error(err)
			}
			if err = lost.Attempt(t.Context(), hop); err != nil {
				t.Error(err)
			}
			got := lost.Counters()["event_lost"]
			if req.Identity.Session != nil && got != 2 || req.Identity.Session == nil && got != 1 {
				t.Errorf("lost events %d", got)
			}
		})
	}
}

func TestUnknownEventAttribution(t *testing.T) {
	d, req, _ := setup(t, "new-ask")
	f := New(d, Options{})
	rep, err := f.Route(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	attempt := contract.Attempt{Receipt: rep.Receipt, ModelGroup: "removed-group", ModelID: "opaque-deployment", ErrorClass: new("rate_limit")}
	out := contract.Outcome{Receipt: rep.Receipt, Kind: contract.OutcomeSuccess, Served: &contract.Served{ModelGroup: attempt.ModelGroup, ModelID: attempt.ModelID, APIBase: "http://127.0.0.1"}}
	for i, event := range []func() error{func() error { return f.Attempt(t.Context(), attempt) }, func() error { return f.Outcome(t.Context(), out) }} {
		if err := event(); err != nil {
			t.Fatal(err)
		}
		if got := f.Counters()["event_attribution_unknown"]; got != uint64(i+1) {
			t.Errorf("after event %d: attribution_unknown=%d, want %d", i+1, got, i+1)
		}
	}
}
