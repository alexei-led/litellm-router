package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func TestRouteAdmission(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*contract.RouteRequest)
		want error
	}{
		{"tenant", func(r *contract.RouteRequest) { r.Identity.Tenant = "other" }, ErrUnavailable},
		{"alias", func(r *contract.RouteRequest) { r.RequestedModel = "router/missing" }, ErrInvalidRequest},
		{"non-catalog alias", func(r *contract.RouteRequest) { r.RequestedModel = "gateway/missing" }, ErrInvalidRequest},
		{"group byte length", func(r *contract.RouteRequest) { r.Identity.Group = strings.Repeat("é", 129) }, ErrInvalidRequest},
		{"protocol", func(r *contract.RouteRequest) { r.Protocol = "invalid" }, ErrInvalidRequest},
		{"group separator", func(r *contract.RouteRequest) { r.Identity.Group = "x\x1fy" }, ErrInvalidRequest},
		{"principal separator", func(r *contract.RouteRequest) { r.Identity.Principal = "x\x1fy" }, ErrInvalidRequest},
		{"session separator", func(r *contract.RouteRequest) { r.Identity.Session = new("x\x1fy") }, ErrInvalidRequest},
		{"child separator", func(r *contract.RouteRequest) { r.Identity.Child = "x\x1fy" }, ErrInvalidRequest},
		{"tenant colon", func(r *contract.RouteRequest) { r.Identity.Tenant = "x:y" }, ErrInvalidRequest},
		{"tenant unicode", func(r *contract.RouteRequest) { r.Identity.Tenant = "é" }, ErrInvalidRequest},
		{"tenant length", func(r *contract.RouteRequest) { r.Identity.Tenant = strings.Repeat("t", 129) }, ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, r, mem := setup(t, "new-ask")
			tc.edit(&r)
			f := New(d, Options{})
			if _, err := f.Route(t.Context(), r); !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
			if _, ok, e := mem.Read(t.Context(), scopeOf(r)); ok || e != nil {
				t.Errorf("rejected route wrote state")
			}
		})
	}
}

func TestSessionlessRouteUsesConfiguredAliasDefaultGroup(t *testing.T) {
	row := loadCase(t, "no-scope")
	row.Given.Catalog.Path = nil
	row.Given.Catalog.Value.AliasDefaults["gateway/auto"] = "route-small"
	d, req, _ := setup(t, "no-scope")
	req.RequestedModel = "gateway/auto"
	d.Catalogs = fixtureCatalog(t, row)
	d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		return *row.Given.Classifier.Rating, nil
	})
	f := New(d, Options{})
	t.Cleanup(func() {
		if err := f.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	reply, err := f.Route(t.Context(), req)
	if err != nil || value(reply.Model) != "route-small" {
		t.Fatalf("expected default-domain route-small, got %q, %v", value(reply.Model), err)
	}
}

func TestRolloutRecords(t *testing.T) {
	for _, tc := range []struct {
		name      string
		engine    contract.RolloutEngine
		rollout   contract.RolloutState
		want      contract.Reason
		wantState bool
	}{
		{"off", contract.RolloutTable, contract.RolloutOff, contract.ReasonNoScope, false},
		{"auto off", contract.RolloutAuto, contract.RolloutOff, contract.ReasonNoScope, false},
		{"auto live", contract.RolloutAuto, contract.RolloutLive, contract.ReasonCostUnknown, true},
		{"auto shadow", contract.RolloutAuto, contract.RolloutShadow, contract.ReasonShadow, true},
		{"shadow", contract.RolloutTable, contract.RolloutShadow, contract.ReasonShadow, true},
		{"live", contract.RolloutTable, contract.RolloutLive, contract.ReasonNewAsk, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, mem := setup(t, "new-ask")
			row := loadCase(t, "new-ask")
			row.Given.Catalog.Path = nil
			row.Given.Catalog.Value.Rollout = &contract.Rollout{Engine: tc.engine, State: tc.rollout}
			row.Given.Catalog.Value.RoutingEngine = nil
			row.Given.Catalog.Value.AliasDefaults["router/auto"] = "route-big"
			d.Catalogs = fixtureCatalog(t, row)
			sink := new(recordQueueStub)
			d.Records = sink
			calls := make(chan struct{}, 1)
			d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
				calls <- struct{}{}
				return *row.Given.Classifier.Rating, nil
			})
			f := New(d, Options{})
			rep, err := f.Route(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Reason != tc.want {
				t.Errorf("reason = %s", rep.Reason)
			}
			if tc.rollout != contract.RolloutLive {
				if rep.Model != nil || len(rep.Patch)+len(rep.History)+len(rep.Fallbacks) != 0 {
					t.Errorf("not alias passthrough: %+v", rep)
				}
			}
			if err = f.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			claims, err := d.Receipt.Verify(rep.Receipt)
			if err != nil {
				t.Fatal(err)
			}
			got, ok, err := mem.Read(t.Context(), scopeOf(req))
			if err != nil {
				t.Fatal(err)
			}
			if ok != tc.wantState || stateless(claims) == tc.wantState {
				t.Fatalf("scope: state=%t, claims=%+v", ok, claims)
			}
			if tc.wantState {
				p := got.Pend[req.AttemptID]
				want := "route-small"
				if tc.rollout == contract.RolloutShadow || tc.engine == contract.RolloutAuto {
					want = "route-big"
				}
				selectedVote := tc.engine == contract.RolloutAuto && tc.rollout == contract.RolloutLive
				if p.M != want || p.R == nil || (p.V == nil) != selectedVote || p.PT != (tc.rollout == contract.RolloutShadow) || (got.Auto != nil) != (tc.engine == contract.RolloutAuto) {
					t.Errorf("committed route did not follow rollout: %+v", p)
				}
				rows := sink.Records()
				if len(rows) != 1 {
					t.Fatalf("record count = %d", len(rows))
				}
				raw, err := json.Marshal(rows[0])
				if err != nil {
					t.Fatal(err)
				}
				var d records.Decision
				if err = json.Unmarshal(raw, &d); err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				pt, hasPT := fields["pt"]
				if tc.rollout == contract.RolloutShadow {
					if string(pt) != "true" {
						t.Fatalf("passthrough record lacks pt: true: %s", raw)
					}
				} else if rep.Model == nil || hasPT {
					t.Fatalf("explicit reply must name a model and omit pt in its record: %+v, %s", rep, raw)
				}
				proposal, other := d.Table, d.Auto
				wantProposal := records.Alias("route-small")
				if tc.engine == contract.RolloutAuto {
					proposal, other = d.Auto, d.Table
					wantProposal = "route-big"
				}
				if proposal == nil || proposal.Alias != wantProposal || other != nil || d.Selected == nil || string(d.Selected.Alias) != want || d.Rating == nil {
					t.Fatalf("record: %s", raw)
				}
				if tc.engine == contract.RolloutAuto && tc.rollout == contract.RolloutShadow && (proposal.Effort != "high" || d.Selected.Effort != "none") {
					t.Errorf("record must distinguish the proposal from the served route: %s", raw)
				}
			} else if len(calls) != 0 || len(sink.Records()) != 0 {
				t.Error("off ran decision or wrote record")
			}
		})
	}
}

func TestLateAdviceAndClose(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "late advice", true: "late failure"}[fail], func(t *testing.T) {
			d, req, mem := setup(t, "new-ask")
			r := loadCase(t, "new-ask").Given.Classifier.Rating
			started, release := make(chan struct{}), make(chan struct{})
			d.Raters = raterFunc(func(ctx context.Context, _ rating.Request) (contract.ClassifierRating, error) {
				close(started)
				select {
				case <-release:
					if fail {
						return contract.ClassifierRating{}, errors.New("offline")
					}
					return *r, nil
				case <-ctx.Done():
					return contract.ClassifierRating{}, ctx.Err()
				}
			})
			f := New(d, Options{Budget: 80 * time.Millisecond})
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			reply, err := f.Route(parent, req)
			if err != nil {
				t.Fatal(err)
			}
			if reply.Reason != contract.ReasonClassifierUnavailable || reply.Model != nil {
				t.Fatalf("deadline reply: %+v", reply)
			}
			<-started
			cancel()
			short, stop := context.WithCancel(t.Context())
			stop()
			if err = f.Close(short); !errors.Is(err, context.Canceled) {
				t.Fatalf("close finished before late job: %v", err)
			}
			close(release)
			if err = f.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, ok, e := mem.Read(t.Context(), scopeOf(req))
			if e != nil || !ok {
				t.Fatalf("read: %t %v", ok, e)
			}
			p := got.Pend[req.AttemptID]
			if got.Lease != nil || got.Vote.T != 1 || (p.R == nil) != fail || (!fail && (!bool(p.R.Due) || p.V == nil)) {
				t.Errorf("late update: %+v, %+v", got, p)
			}
		})
	}
}

func TestRouteBudgetAndStoreFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    Options
		bad     failedStore
		gen     func() (string, error)
		noWrite bool
	}{
		{"budget", Options{Budget: time.Millisecond}, failedStore{}, nil, true},
		{"holds", Options{}, failedStore{holds: true}, nil, true},
		{"begin", Options{}, failedStore{begin: true}, nil, true},
		{"commit", Options{}, failedStore{commit: true}, nil, false},
		{"id", Options{}, failedStore{}, func() (string, error) { return "", errors.New("entropy error") }, true},
		{"receipt", Options{}, failedStore{}, func() (string, error) { return "bad", nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, mem := setup(t, "new-ask")
			tc.bad.Store = mem
			d.Store = tc.bad
			if tc.gen != nil {
				d.NewID = tc.gen
			}
			f := New(d, tc.opts)
			if _, err := f.Route(t.Context(), req); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("error = %v", err)
			}
			rec, ok, _ := mem.Read(t.Context(), scopeOf(req))
			if ok == tc.noWrite || len(rec.Pend) > 0 {
				t.Errorf("partial route state: %+v", rec)
			}
		})
	}
}

type waitStore struct {
	*state.Memory
	read chan struct{}
}

func (s waitStore) Read(ctx context.Context, k [32]byte) (state.Record, bool, error) {
	r, ok, e := s.Memory.Read(ctx, k)
	select {
	case s.read <- struct{}{}:
	default:
	}
	return r, ok, e
}

func TestBoundedWaitChecksLineageBeforeHashing(t *testing.T) {
	for _, tc := range []struct {
		name             string
		stored, incoming uint64
		wantCall         bool
	}{
		{"same count", 2, 2, true},
		{"longer stored lineage", 3, 2, false},
		{"stored count exceeds int", math.MaxUint64, math.MaxUint64, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, mem := setup(t, "continuation")
			scope := scopeOf(req)
			mem.Put(scope, state.Record{Lin: &contract.Lineage{C: tc.stored, H: "prefix"}}, time.Hour)
			f := New(d, Options{BoundedWait: 100 * time.Millisecond})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			called := false
			settled, err := f.wait(ctx, scope, state.BeginInput{
				Lineage: contract.Lineage{C: tc.incoming},
				PrefixHash: func(count int) (string, bool) {
					called = true
					if count != 2 {
						t.Errorf("PrefixHash count = %d, want 2", count)
					}
					return "prefix", true
				},
			})
			if err != nil || settled || called != tc.wantCall {
				t.Fatalf("settled=%t, err=%v, called=%t; want unsettled and called=%t", settled, err, called, tc.wantCall)
			}
		})
	}
}

func TestAutoWaitForProposedPin(t *testing.T) {
	for _, settle := range []bool{true, false} {
		t.Run(fmt.Sprintf("settle=%t", settle), func(t *testing.T) {
			d, req, mem := autoSetup(t, autoCase(t))
			ask := New(d, Options{})
			reply := routeOK(t, ask, req)
			r := autoRead(t, mem, req)
			read := make(chan struct{}, 1)
			d.Store = waitStore{mem, read}
			f := New(d, Options{BoundedWait: 250 * time.Millisecond})
			// Settle only after the first read has captured the unconfirmed pin.
			done := make(chan bool, 1)
			go func() {
				settled, err := f.wait(t.Context(), scopeOf(req), state.BeginInput{
					Lineage:    contract.Lineage{C: r.Lin.C + 2},
					PrefixHash: func(int) (string, bool) { return r.Lin.H, true },
				})
				if err != nil {
					t.Error(err)
				}
				done <- settled
			}()
			select {
			case <-read:
			case <-time.After(time.Second):
				t.Fatal("wait did not read the proposed pin")
			}
			if settle {
				autoSuccess(t, ask, reply, "route-small")
			} else {
				p := r.Pend[req.AttemptID]
				p.Exp = uint64(fixedClock().UnixMilli())
				r.Pend[req.AttemptID] = p
				mem.Put(scopeOf(req), r, time.Hour)
			}
			if got := <-done; got != settle {
				t.Fatalf("settled=%t, want %t", got, settle)
			}
			if !settle && autoRead(t, mem, req).Pin.Proposal == nil {
				t.Fatal("expiry invalidated the proposal")
			}
		})
	}
}

func TestBoundedWait(t *testing.T) {
	for _, tc := range []struct {
		name   string
		settle bool
		pin    string
	}{{"settled", true, "route-big"}, {"expires", false, "route-small"}} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, mem := setup(t, "continuation")
			scope := scopeOf(req)
			old, _, err := mem.Read(t.Context(), scope)
			if err != nil {
				t.Fatal(err)
			}
			old.N = new(uint64(2))
			old.Pend = map[string]contract.Pending{decisionID: {M: "route-big", E: "high", D: "mock-a", P: "mock-a", Own: new(false), C: old.Lin.C, Exp: uint64(fixedClock().Add(time.Minute).UnixMilli()), Seq: 2, Tier: new(contract.TierHigh)}}
			mem.Put(scope, old, time.Hour)
			read := make(chan struct{}, 1)
			d.Store = waitStore{mem, read}
			f := New(d, Options{BoundedWait: 50 * time.Millisecond})
			done := make(chan struct{})
			if tc.settle {
				go func() {
					defer close(done)
					select {
					case <-read:
					case <-t.Context().Done():
						return
					}
					_, e := mem.Settle(t.Context(), scope, state.SettleInput{AttemptID: decisionID, Kind: contract.OutcomeSuccess, ScopeTTL: time.Hour, Served: &state.ServedRoute{Model: "route-big", Domain: "mock-a"}})
					if e != nil {
						t.Error(e)
					}
				}()
			} else {
				close(done)
			}
			rep, err := f.Route(t.Context(), req)
			<-done
			if err != nil || value(rep.Model) != "route-big" {
				t.Fatalf("continued route = %s, %v; want route-big", value(rep.Model), err)
			}
			rec, ok, err := mem.Read(t.Context(), scope)
			if err != nil || !ok || rec.Pin == nil || rec.Pin.M != tc.pin {
				t.Fatalf("settled pin = %+v, %v; want %s", rec.Pin, err, tc.pin)
			}
		})
	}
}

func TestNoneKeepsPinAndHeldPinRestages(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "pin", true: "held"}[held], func(t *testing.T) {
			d, req, mem := setup(t, "continuation")
			req.Request.Messages = req.Request.Messages[:2]
			if held {
				if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-small"), time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			sink := new(recordQueueStub)
			d.Records = sink
			f := New(d, Options{})
			rep, err := f.Route(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			rows := sink.Records()
			if len(rows) != 1 {
				t.Fatalf("decision records %d", len(rows))
			}
			raw, _ := json.Marshal(rows[0])
			var drow records.Decision
			if err = json.Unmarshal(raw, &drow); err != nil || drow.Point != records.PointContinuation {
				t.Fatalf("point = %s, %v", drow.Point, err)
			}
			got, _, err := mem.Read(t.Context(), scopeOf(req))
			if err != nil {
				t.Fatal(err)
			}
			p := got.Pend[req.AttemptID]
			if !held && (value(rep.Model) != "route-small" || p.M != "route-small") || held && (rep.Reason != contract.ReasonHold || value(rep.Model) != "route-big" || p.M != "route-big") {
				t.Errorf("reply %+v, pending %+v", rep, p)
			}
		})
	}
}

func TestUUIDv7Generated(t *testing.T) {
	d, req, _ := setup(t, "new-ask")
	d.NewID = nil
	f := New(d, Options{})
	rep, err := f.Route(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if err = rep.Validate(); err != nil || !strings.HasPrefix(rep.DecisionID, "018bcfe5-6800-7") {
		t.Fatalf("decision ID %q: %v", rep.DecisionID, err)
	}
	c, err := d.Receipt.Verify(rep.Receipt)
	if err != nil || c.DecisionID != rep.DecisionID || c.Sequence != 1 {
		t.Fatalf("claims %+v: %v", c, err)
	}
	f.deps.Receipt = receipt.New(nil, nil)
	if _, err = f.Route(t.Context(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("empty signing key: %v", err)
	}
}

func TestSameTaskDowngradeRequiresCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sameTask contract.Probability
		want     string
	}{{"same task", 1, "route-big"}, {"different task", 0, "route-small"}} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, mem := setup(t, "classifier-unavailable-eligible-pin")
			scope := scopeOf(req)
			rec, ok, err := mem.Read(t.Context(), scope)
			if !ok || err != nil {
				t.Fatalf("read: %t %v", ok, err)
			}
			rec.Vote = &contract.Vote{Dwell: 100, M: 1, L: []contract.VoteEntry{{Tier: contract.TierLow, N: *rec.N, K: 2}}}
			mem.Put(scope, rec, time.Hour)
			d.Cost = func(policy.CostInput) policy.CostEstimate {
				return policy.CostEstimate{Known: true, Stay: policy.Arm{Known: true, HorizonUSD: 1}, Move: policy.Arm{Known: true, HorizonUSD: .5}}
			}
			d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
				return contract.ClassifierRating{Tier: contract.TierLow, Act: contract.ActivityDocs, Conf: 1, P: contract.TierProbabilities{Low: 1}, Continuation: contract.Nullable[contract.Probability]{Present: true, Value: new(tc.sameTask)}}, nil
			})
			f := New(d, Options{})
			reply, err := f.Route(t.Context(), req)
			if err != nil || value(reply.Model) != tc.want {
				t.Fatalf("reply %s (%s), %v; want %s", value(reply.Model), reply.Reason, err, tc.want)
			}
		})
	}
}

func TestCatalogClientReuse(t *testing.T) {
	raters := NewRaters(rating.Deps{Now: fixedClock, HTTP: &http.Client{}})
	cfg := catalog.ClientConfig{API: catalog.APIOllama, Endpoint: "http://127.0.0.1:11434/api/chat", Model: "qwen3.5:9b", TimeoutMS: 1500}
	first := raters.Client(tenant, cfg)
	if first == nil || raters.Client(tenant, cfg) != first || raters.Client("other", cfg) == first {
		t.Fatal("client must retain breaker per tenant")
	}
	cfg.TimeoutMS--
	if changed := raters.Client(tenant, cfg); changed == nil || changed == first {
		t.Fatal("client did not update on catalog change")
	}
	cfg.Endpoint = "not an endpoint"
	if invalid := raters.Client(tenant, cfg); invalid != nil {
		t.Fatal("inadmissible config retained a client")
	}
}

func TestTablePinCountsUnknownCachePricing(t *testing.T) {
	const name = "vision-table-cold-cost"
	for _, observed := range []bool{false, true} {
		d, req, store := setup(t, name)
		row := loadCase(t, name)
		const alias = "deepseek-flash"
		model := row.Given.Catalog.Value.Models[alias]
		model.Extra["cache"] = json.RawMessage(`{"mode":"automatic","effortScope":"unknown"}`)
		model.Extra["cacheRead"] = json.RawMessage(`500`)
		row.Given.Catalog.Value.Models[alias] = model
		req.RequestedModel = "router/pin-micro"
		row.Given.Catalog.Value.AliasDefaults[req.RequestedModel] = "route-small"
		d.Catalogs = fixtureCatalog(t, row)
		var want uint64
		if observed {
			c, _ := d.Catalogs.Get(req.Identity.Tenant)
			m, _ := c.Model(alias)
			key := policy.CacheIdentity(m, "", contract.EffortMedium, c.CacheFor(alias))
			at := uint64(fixedClock().UnixMilli()) // #nosec G115 -- The fixture clock is after the Unix epoch.
			store.Put(scopeOf(req), state.Record{Cache: map[string]contract.CacheObservation{key: {At: at, Reads: 100, Out: 10}}}, time.Hour)
			want = 1
		}
		f := New(d, Options{})
		t.Cleanup(func() { _ = f.Close(t.Context()) })
		reply, err := f.Route(t.Context(), req)
		if got := f.Counters()["cost_unknown"]; err != nil || reply.Reason != contract.ReasonPinModel || got != want {
			t.Errorf("observed=%t: reason=%s cost_unknown=%d error=%v; want pin_model and %d", observed, reply.Reason, got, err, want)
		}
	}
}

func TestRecordedCostEstimatedMatchesRecordedArm(t *testing.T) {
	d, _, _ := setup(t, "new-ask")
	sink := new(recordQueueStub)
	d.Records = sink
	f := New(d, Options{})
	decision := policy.Decision{Reason: contract.ReasonNewAsk, Estimated: true,
		Estimate: &policy.Estimate{Cost: policy.CostEstimate{Known: true, Move: policy.Arm{Known: true, Warm: true, HorizonUSD: 1}}}}
	f.recordDecision(receipt.Claims{Tenant: tenant, DecisionID: decisionID, AttemptID: attemptID}, nil,
		contract.Rollout{State: contract.RolloutLive, Engine: contract.RolloutTable}, records.Point("new_ask"), decision, nil,
		policy.Selection{Alias: "route-small", Effort: contract.EffortLow}, nil, nil, nil)
	if err := f.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows := sink.Records()
	if len(rows) != 1 {
		t.Fatalf("want one decision, got %d", len(rows))
	}
	raw, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	var record records.Decision
	if err = json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.Cost.Estimated || record.Cost.MoveUSD != 1 || f.Counters()["secondary_estimated"] != 1 {
		t.Fatalf("estimate cause must not relabel a measured move: %s, %v", raw, f.Counters())
	}
}

func TestAutoStayOnlyEstimateIsRecorded(t *testing.T) {
	for _, observed := range []bool{false, true} {
		t.Run(fmt.Sprintf("observed_stay=%t", observed), func(t *testing.T) {
			row := autoCase(t)
			for _, alias := range []contract.CatalogName{"route-small", "route-big"} {
				model := row.Given.Catalog.Value.Models[alias]
				model.Extra["input"], model.Extra["output"] = json.RawMessage(`1`), json.RawMessage(`2`)
			}
			row.Given.Catalog.Value.Extra["cache"] = json.RawMessage(`{"mode":"disabled","effortScope":"separate"}`)
			d, req, mem := autoSetup(t, row)
			routeOK(t, New(d, Options{}), req)
			r := autoRead(t, mem, req)
			r.Cache = map[string]contract.CacheObservation{"mock-a/route-big//high": {In: 100}}
			if observed {
				r.Cache["mock-a/route-small//low"] = contract.CacheObservation{In: 100}
			}
			mem.Put(scopeOf(req), r, time.Hour)
			sink := new(recordQueueStub)
			d.Records = sink
			f := New(d, Options{})
			req = nextAuto(t, req, 2, "classifier-unavailable-eligible-pin")
			req.AllowedModels = []string{"route-big"}
			if reply := routeOK(t, f, req); value(reply.Model) != "route-big" {
				t.Fatalf("expected the admitted model, got %+v", reply)
			}
			if err := f.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			rows := sink.Records()
			if len(rows) != 1 {
				t.Fatalf("expected one record, got %d", len(rows))
			}
			data, err := json.Marshal(rows[0])
			if err != nil {
				t.Fatal(err)
			}
			var record records.Decision
			if err := json.Unmarshal(data, &record); err != nil || record.Cost.Unknown || record.Cost.Estimated == observed ||
				(f.Counters()["secondary_estimated"] == 1) == observed {
				t.Fatalf("wrong telemetry with observed stay=%t: record=%s counters=%v err=%v", observed, data, f.Counters(), err)
			}
		})
	}
}

func TestEstimatedCostIsInternal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason contract.Reason
	}{
		{"vision-auto-cold-cost", contract.ReasonNewAsk},
		{"vision-table-cold-cost", contract.ReasonNewAsk},
		{"vision-auto-cold-cap", contract.ReasonGateRejected},
		{"vision-table-cold-cap", contract.ReasonGateRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, _ := setup(t, tc.name)
			row := loadCase(t, tc.name)
			d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
				return *row.Given.Classifier.Rating, nil
			})
			sink := new(recordQueueStub)
			d.Records = sink
			f := New(d, Options{})
			reply, err := f.Route(t.Context(), req)
			if err != nil || reply.Reason != tc.reason {
				t.Fatalf("estimated cause changed wire reason, want %s: %+v, %v", tc.reason, reply, err)
			}
			if err := f.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			rows := sink.Records()
			if len(rows) != 1 {
				t.Fatalf("want one decision, got %d", len(rows))
			}
			raw, err := json.Marshal(rows[0])
			if err != nil {
				t.Fatal(err)
			}
			var record records.Decision
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			if !record.Cost.Estimated || record.Cost.Unknown || record.Cost.MoveUSD <= 0 || f.Counters()["secondary_estimated"] != 1 {
				t.Fatalf("estimated cause was not counted separately: %s, %v", raw, f.Counters())
			}
		})
	}
}
