package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func autoCase(t *testing.T) fixture.RouteCase {
	t.Helper()
	row := loadCase(t, "cost-unknown")
	row.Given.Catalog.Value.Policy = json.RawMessage(`{"reviewEveryRequests":0}`)
	row.Given.Catalog.Value.Models["route-small"].Extra["capability"] = json.RawMessage(`{"low":1}`)
	row.Given.Catalog.Value.Models["route-big"].Extra["capability"] = json.RawMessage(`{"high":3}`)
	return row
}

func autoSetup(t *testing.T, row fixture.RouteCase, classifier ...string) (Deps, contract.RouteRequest, *state.Memory) {
	t.Helper()
	d, req, mem := setup(t, "new-ask")
	d.Catalogs = fixtureCatalog(t, row, classifier...)
	d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		return *row.Given.Classifier.Rating, nil
	})
	req.Request.OutputConfig = json.RawMessage(`{"effort":"low"}`)
	req.AllowedModels = []string{"router/auto", "route-small", "route-big"}
	return d, req, mem
}

func routeOK(t *testing.T, f *Flow, req contract.RouteRequest) contract.RouteReply {
	t.Helper()
	reply, err := f.Route(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func autoSuccess(t *testing.T, f *Flow, reply contract.RouteReply, group string) {
	t.Helper()
	err := f.Outcome(t.Context(), contract.Outcome{Receipt: reply.Receipt, Kind: contract.OutcomeSuccess,
		Served: &contract.Served{ModelGroup: group, ModelID: "mock-deployment", APIBase: "http://127.0.0.1"},
		Usage:  &contract.Usage{Input: 20, Output: 4}})
	if err != nil {
		t.Fatal(err)
	}
}

func autoRead(t *testing.T, store state.Store, req contract.RouteRequest) state.Record {
	t.Helper()
	r, ok, err := store.Read(t.Context(), scopeOf(req))
	if !ok || err != nil {
		t.Fatalf("scope read: %t, %v", ok, err)
	}
	return r
}

func nextAuto(t *testing.T, req contract.RouteRequest, id int, fixture string) contract.RouteRequest {
	t.Helper()
	req.AttemptID = fmt.Sprintf("018bcfe5-6800-7000-8000-%012x", id)
	req.Request.Messages = loadCase(t, fixture).Expect.Projection.Request.Messages
	return req
}

// Streamed requests have no successful outcome until the terminal seam is verified.
func TestAutoStreamedDowngrade(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing_price=%t", missing), func(t *testing.T) {
			row := autoCase(t)
			row.Given.Catalog.Value.Policy = json.RawMessage(`{"reviewEveryRequests":0,"minDwellRequests":2,"downgradeVotes":2}`)
			for name, price := range map[contract.CatalogName]string{"route-big": "10", "route-small": "1"} {
				if missing && name == "route-big" {
					continue
				}
				m := row.Given.Catalog.Value.Models[name]
				m.Extra["input"], m.Extra["output"] = json.RawMessage(price), json.RawMessage(price)
			}
			d, req, mem := autoSetup(t, row)
			answer := *row.Given.Classifier.Rating
			answer.Tier, answer.P, answer.Conf = contract.TierHigh, contract.TierProbabilities{High: 1}, 1
			answer.Continuation.Value = new(contract.Probability(0.4))
			d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) { return answer, nil })
			f := New(d, Options{})
			// The downgrade mass clears the ordinary bar, not the unknown-tax maximum.
			for i := range 4 {
				want, dwell := "route-big", uint64(i)
				if i == 3 && !missing {
					want, dwell = "route-small", 0
				}
				if i > 0 {
					answer.Tier, answer.P = contract.TierMicro, contract.TierProbabilities{Micro: 0.93, Low: 0.07}
					req.AttemptID = fmt.Sprintf("018bcfe5-6800-7000-8000-%012x", i+1)
					req.Request.Messages = append(req.Request.Messages,
						contract.Message{Role: "assistant", Content: []contract.Block{{Type: "text", Text: new("Done.")}}},
						contract.Message{Role: "user", Content: []contract.Block{{Type: "text", Text: new("Another easy question.")}}})
				}
				reply := routeOK(t, f, req)
				r := autoRead(t, mem, req)
				if i == 3 && (reply.Reason == contract.ReasonCostUnknown) != missing {
					t.Fatalf("missing price=%t: final reason=%s", missing, reply.Reason)
				}
				if value(reply.Model) != want || r.Pin == nil || r.Pin.M != want || r.Pin.Proposal == nil || r.Vote.M != 1 ||
					r.Vote.Dwell != dwell || value(r.Auto.Demand) != []uint8{3, 3, 0, 0}[i] ||
					len(r.Cache)+len(r.Output)+len(r.Prov) != 0 || value(r.Auto.Obs) != 0 {
					t.Fatalf("ask %d: got %q (%s), want %q; pin=%+v vote=%+v demand=%d", i+1, value(reply.Model), reply.Reason, want, r.Pin, r.Vote, value(r.Auto.Demand))
				}
			}
		})
	}
}

func TestAutoAskSettleContinue(t *testing.T) {
	d, req, mem := autoSetup(t, autoCase(t))
	f := New(d, Options{})
	reply := routeOK(t, f, req)
	r := autoRead(t, mem, req)
	p := r.Pend[req.AttemptID]
	if value(reply.Model) != "route-small" || r.Auto == nil || value(r.Auto.Demand) != 1 || value(r.Auto.RoutedDemand) != 1 || r.Pin == nil || r.Pin.Proposal == nil ||
		p.PT || p.A == nil || value(p.A.Demand) != 1 || value(p.A.Accept) != 1 || p.A.Change == nil || p.A.Change.CE != 1 || p.R == nil || p.V != nil || len(r.Vote.L) != 1 {
		t.Fatalf("ask did not install demand, acceptance and vote: reply=%+v auto=%+v pending=%+v", reply, r.Auto, p)
	}
	autoSuccess(t, f, reply, "route-small")
	r = autoRead(t, mem, req)
	if r.Pin == nil || r.Pin.M != "route-small" || r.Pin.Proposal != nil || value(r.Auto.Demand) != 1 || r.Auto.Mode.Value == nil ||
		r.Vote.T != 1 || len(r.Vote.L) != 1 || r.Vote.Dwell != 0 || len(r.Cache) != 1 || len(r.Output) != 1 || value(r.Auto.Obs) != 1 {
		t.Fatalf("success did not acknowledge the actual pair: %+v", r)
	}
	req = nextAuto(t, req, 2, "continuation")
	reply = routeOK(t, f, req)
	r = autoRead(t, mem, req)
	p = r.Pend[req.AttemptID]
	if value(reply.Model) != "route-small" || reply.Reason != contract.ReasonPinned || p.A != nil || p.V != nil || r.Vote.T != 1 {
		t.Fatalf("continuation changed demand or clock: reply=%+v pending=%+v", reply, p)
	}
}

func TestAutoLateAskVotesOnce(t *testing.T) {
	row := autoCase(t)
	d, req, mem := autoSetup(t, row, `{"active":"ollama","deadlineMs":5,"timeoutMs":1500}`)
	answer := *row.Given.Classifier.Rating
	answer.Tier, answer.P = contract.TierHigh, contract.TierProbabilities{High: 1}
	release := make(chan struct{})
	d.Raters = raterFunc(func(ctx context.Context, _ rating.Request) (contract.ClassifierRating, error) {
		select {
		case <-release:
			return answer, nil
		case <-ctx.Done():
			return contract.ClassifierRating{}, ctx.Err()
		}
	})
	f := New(d, Options{})
	reply := routeOK(t, f, req)
	if reply.Model != nil || reply.Reason != contract.ReasonClassifierUnavailable {
		t.Fatalf("deadline reply: %+v", reply)
	}
	autoSuccess(t, f, reply, "route-small")
	close(release)
	if err := f.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := autoRead(t, mem, req)
	if r.Rate == nil || !r.Rate.Due || value(r.Rate.T) != 1 || r.Rate.K != 2 || len(r.Vote.L) != 1 || r.Vote.L[0].Tier != contract.TierHigh || value(r.Auto.Demand) != 0 {
		t.Fatalf("late rate must vote but not adopt demand: %+v", r)
	}
	req = nextAuto(t, req, 2, "continuation")
	reply = routeOK(t, f, req)
	r = autoRead(t, mem, req)
	p := r.Pend[req.AttemptID]
	if value(reply.Model) != "route-big" || r.Rate.Due || r.Vote.T != 1 || len(r.Vote.L) != 1 || p.R != nil || p.V != nil || p.A == nil || value(p.A.Demand) != 3 {
		t.Fatalf("late answer was not consumed once: reply=%+v pending=%+v record=%+v", reply, p, r)
	}
	autoSuccess(t, f, reply, "route-big")
	if r = autoRead(t, mem, req); value(r.Auto.Demand) != 3 || len(r.Vote.L) != 1 {
		t.Fatalf("unexpected late decision state: %+v", r)
	}
}

func TestAutoEscalationHeadroom(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		t.Run(fmt.Sprintf("exhausted=%t", exhausted), func(t *testing.T) {
			d, req, mem := autoSetup(t, autoCase(t))
			f := New(d, Options{})
			autoSuccess(t, f, routeOK(t, f, req), "route-small")
			req = nextAuto(t, req, 2, "escalation-unconsumed-new-ask")
			if exhausted {
				req.AllowedModels = []string{"route-small"}
			}
			reply := routeOK(t, f, req)
			r := autoRead(t, mem, req)
			want := "route-big"
			if exhausted {
				want = "route-small"
			}
			if value(reply.Model) != want || value(r.Auto.Demand) != 2 || value(r.Auto.Headroom) != exhausted || r.Auto.EP.Value != nil || !exhausted && value(r.Pend[req.AttemptID].A.Esc) != 2 || r.Fail == nil || value(r.Fail.Idx) != 6 || r.Fail.Hold != 4 || r.Vote.T != 2 {
				t.Fatalf("escalation: reply=%+v auto=%+v failure=%+v", reply, r.Auto, r.Fail)
			}
			autoSuccess(t, f, reply, want)
			if !exhausted {
				if r = autoRead(t, mem, req); r.Auto.EP.Value != nil {
					t.Fatal("success did not acknowledge stronger route")
				}
				return
			}
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
			req.AllowedModels = []string{"route-small", "route-big"}
			req.Request.Messages = append(req.Request.Messages,
				contract.Message{Role: "assistant", Content: []contract.Block{{Type: "text", Text: new("Response.")}}},
				contract.Message{Role: "user", Content: []contract.Block{{Type: "text", Text: new("Continue the task.")}}})
			reply = routeOK(t, f, req)
			r = autoRead(t, mem, req)
			if value(reply.Model) != "route-big" || value(r.Auto.Headroom) || r.Auto.EP.Value != nil || value(r.Pend[req.AttemptID].A.Esc) != 3 || value(r.Auto.Demand) != 2 || r.Fail.Hold != 4 {
				t.Fatalf("headroom retry consumed another failure or failed to move: %+v, %+v, %+v", reply, r.Auto, r.Fail)
			}
		})
	}
}

func TestAutoTemporaryOverrides(t *testing.T) {
	for _, kind := range []string{"explicit", "keyword free", "keyword busy"} {
		t.Run(kind, func(t *testing.T) {
			row := autoCase(t)
			d, req, mem := autoSetup(t, row)
			var calls atomic.Int32
			d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
				calls.Add(1)
				return *row.Given.Classifier.Rating, nil
			})
			f := New(d, Options{})
			autoSuccess(t, f, routeOK(t, f, req), "route-small")
			if kind == "keyword busy" {
				r := autoRead(t, mem, req)
				r.Lease = &contract.Lease{A: decisionID, Exp: uint64(fixedClock().Add(time.Minute).UnixMilli())}
				mem.Put(scopeOf(req), r, time.Hour)
			}
			req = nextAuto(t, req, 2, "classifier-unavailable-keyword")
			wantReason, wantCalls := contract.ReasonKeyword, int32(1)
			if kind == "explicit" {
				req.RequestedModel = "router/pin-high"
				wantReason = contract.ReasonPinModel
			} else {
				req.Request.Messages[2].Content[0].Text = new("maxthink Solve this.")
				if kind == "keyword free" {
					wantCalls++
				}
			}
			reply := routeOK(t, f, req)
			r := autoRead(t, mem, req)
			p := r.Pend[req.AttemptID]
			if reply.Reason != wantReason || value(reply.Model) != "route-big" || p.A == nil || value(p.A.Tmp) != 2 || p.R != nil || p.V != nil || r.Vote.T != 1 || calls.Load() != wantCalls || (r.Lease != nil) != (kind == "keyword busy") {
				t.Fatalf("override: reply=%+v pending=%+v calls=%d record=%+v", reply, p, calls.Load(), r)
			}
			if kind == "keyword busy" && r.Lease.A != decisionID {
				t.Fatal("keyword displaced the owner")
			}
			autoSuccess(t, f, reply, "route-big")
			retry := req
			retry.AttemptID = "018bcfe5-6800-7000-8000-000000000004"
			if replay := routeOK(t, f, retry); value(replay.Model) != "route-big" || replay.Reason != contract.ReasonPinned || (len(replay.History) > 0) != (kind != "explicit") {
				t.Fatalf("temporary retry: %+v", replay)
			}
			if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-big"), time.Minute); err != nil {
				t.Fatal(err)
			}
			retry.AttemptID = "018bcfe5-6800-7000-8000-000000000005"
			refit := routeOK(t, f, retry)
			r = autoRead(t, mem, req)
			p = r.Pend[retry.AttemptID]
			if value(refit.Model) != "route-small" || refit.Reason != contract.ReasonHold || p.A == nil || value(p.A.Tmp) != 2 || r.Pin.M != "route-small" || value(r.Auto.Demand) != 1 || r.Vote.T != 1 || calls.Load() != wantCalls {
				t.Fatalf("temporary refit touched automatic state: %+v %+v %+v", refit, p, r)
			}
		})
	}
}

func TestAutoOutageReplacesProposal(t *testing.T) {
	d, req, mem := autoSetup(t, autoCase(t))
	f := New(d, Options{})
	first := routeOK(t, f, req)
	d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		return contract.ClassifierRating{}, errors.New("unavailable")
	})
	req = nextAuto(t, req, 2, "classifier-unavailable-eligible-pin")
	reply := routeOK(t, New(d, Options{}), req)
	if err := f.Outcome(t.Context(), contract.Outcome{Receipt: first.Receipt, Kind: contract.OutcomeFailure}); err != nil {
		t.Fatal(err)
	}
	r := autoRead(t, mem, req)
	if value(reply.Model) != "route-small" || r.Pin == nil || r.Pin.Proposal.N != 2 || r.Pend[req.AttemptID].A.Accept != nil || len(r.Vote.L) != 1 {
		t.Fatalf("outage did not retain its own selection: pin=%+v vote=%+v", r.Pin, r.Vote)
	}
}

func TestAutoCashGateAndOutage(t *testing.T) {
	for _, outage := range []bool{false, true} {
		t.Run(fmt.Sprintf("outage=%t", outage), func(t *testing.T) {
			row := autoCase(t)
			d, req, mem := autoSetup(t, row)
			d.Raters = raterFunc(func(_ context.Context, req rating.Request) (contract.ClassifierRating, error) {
				if req.CurrentRequest == "Summarize the example." {
					return *row.Given.Classifier.Rating, nil
				}
				if outage {
					return contract.ClassifierRating{}, errors.New("stub unavailable")
				}
				return contract.ClassifierRating{Tier: contract.TierHigh, Act: contract.ActivityCode, Conf: 1, P: contract.TierProbabilities{High: 1}}, nil
			})
			d.Cost = func(in policy.CostInput) policy.CostEstimate {
				move := policy.Arm{Known: true, HorizonUSD: 1}
				if in.Move.Model == "route-big" {
					move.ColdWriteKnown, move.ColdWriteUSD = true, 3
				}
				return policy.CostEstimate{Known: true, Stay: policy.Arm{Known: true, HorizonUSD: 2}, Move: move}
			}
			f := New(d, Options{})
			autoSuccess(t, f, routeOK(t, f, req), "route-small")
			req = nextAuto(t, req, 2, "classifier-unavailable-eligible-pin")
			reply := routeOK(t, f, req)
			p := autoRead(t, mem, req).Pend[req.AttemptID]
			if value(reply.Model) != "route-small" || p.PT || (reply.Reason == contract.ReasonClassifierUnavailable) != outage {
				t.Fatalf("eligible pin not retained: %+v, %+v", reply, p)
			}
			if !outage && (p.A == nil || value(p.A.Demand) != 3 || p.A.Accept != nil) {
				t.Fatalf("cash gate must leave demand unacknowledged: %+v", p.A)
			}
		})
	}
}

func TestAutoEngineSwitches(t *testing.T) {
	for _, to := range []contract.RolloutEngine{contract.RolloutAuto, contract.RolloutTable} {
		t.Run(string(to), func(t *testing.T) {
			row := autoCase(t)
			from := contract.RolloutTable
			if to == contract.RolloutTable {
				from = contract.RolloutAuto
			}
			row.Given.Catalog.Value.RoutingEngine = nil
			row.Given.Catalog.Value.Rollout.Engine = from
			d, req, mem := autoSetup(t, row)
			f := New(d, Options{})
			autoSuccess(t, f, routeOK(t, f, req), "route-small")
			old := autoRead(t, mem, req)
			row.Given.Catalog.Value.Rollout.Engine = to
			d.Catalogs = fixtureCatalog(t, row)
			second := New(d, Options{})
			req = nextAuto(t, req, 2, "continuation")
			reply := routeOK(t, second, req)
			r := autoRead(t, mem, req)
			wantSeq, wantVotes := old.Pin.Seq, 0
			if to == contract.RolloutAuto {
				wantSeq, wantVotes = 2, 1
			}
			if value(reply.Model) != "route-small" || (r.Auto != nil) != (to == contract.RolloutAuto) || r.Vote.T != 1 || len(r.Vote.L) != wantVotes || r.Vote.ResetN != 1 || r.Pin.Seq != wantSeq || len(r.Cache) != len(old.Cache) || r.Pend[req.AttemptID].R == nil {
				t.Fatalf("switch lost physical state or kept old policy: %+v, %+v", reply, r)
			}
		})
	}
}

func TestAutoConcurrentContinuations(t *testing.T) {
	d, req, mem := autoSetup(t, autoCase(t))
	f := New(d, Options{})
	autoSuccess(t, f, routeOK(t, f, req), "route-small")
	req = nextAuto(t, req, 2, "continuation")
	var wg sync.WaitGroup
	for id := range 12 {
		wg.Go(func() {
			current := req
			current.AttemptID = fmt.Sprintf("018bcfe5-6800-7000-8000-%012x", id+2)
			reply, err := f.Route(t.Context(), current)
			if err != nil || value(reply.Model) != "route-small" || reply.Reason != contract.ReasonPinned {
				t.Errorf("continuation reply %v, %v", reply, err)
			}
		})
	}
	wg.Wait()
	r := autoRead(t, mem, req)
	if value(r.N) != 13 || len(r.Pend) != 4 || r.Vote.T != 1 || value(r.Auto.Demand) != 1 {
		t.Fatalf("concurrent retries changed policy state: %+v", r)
	}
}

type beforeRestageStore struct {
	state.Store
	before func(context.Context, [32]byte) error
}

func (s *beforeRestageStore) Commit(ctx context.Context, scope [32]byte, in state.CommitInput) (state.CommitResult, error) {
	if in.Restage && s.before != nil {
		before := s.before
		s.before = nil
		if err := before(ctx, scope); err != nil {
			return state.CommitResult{}, err
		}
	}
	return s.Store.Commit(ctx, scope, in)
}

func TestAutoDoesNotExposeProvisionalDwell(t *testing.T) {
	d, req, mem := autoSetup(t, autoCase(t))
	routeOK(t, New(d, Options{}), req)
	if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-small"), time.Minute); err != nil {
		t.Fatal(err)
	}
	req = nextAuto(t, req, 2, "continuation")
	req.AllowedModels = []string{"route-small"}
	store := &beforeRestageStore{Store: mem}
	d.Store = store
	f := New(d, Options{})
	next := req
	next.AttemptID = round7Winner
	appendToolLoop(t, &next)
	store.before = func(ctx context.Context, scope [32]byte) error {
		r, _, err := mem.Read(ctx, scope)
		if err != nil {
			return err
		}
		if r.Vote.Dwell != 0 {
			return fmt.Errorf("an ineligible provisional route published dwell %d", r.Vote.Dwell)
		}
		_, err = f.Route(ctx, next)
		return err
	}
	routeOK(t, f, req)
	if r := autoRead(t, mem, req); r.Vote.Dwell != 0 {
		t.Fatalf("ineligible continuations counted dwell: %+v", r.Vote)
	}
}

type countRouteStore struct {
	state.Store
	begins, commits, reads int
	rejectCommit           int
	readErr, commitErr     error
}

func (s *countRouteStore) Begin(ctx context.Context, scope [32]byte, in state.BeginInput) (state.BeginResult, error) {
	s.begins++
	return s.Store.Begin(ctx, scope, in)
}

func (s *countRouteStore) Commit(ctx context.Context, scope [32]byte, in state.CommitInput) (state.CommitResult, error) {
	s.commits++
	if s.commits == s.rejectCommit {
		return state.CommitResult{Conflict: s.commitErr == nil}, s.commitErr
	}
	return s.Store.Commit(ctx, scope, in)
}

func (s *countRouteStore) Read(ctx context.Context, scope [32]byte) (state.Record, bool, error) {
	s.reads++
	if s.readErr != nil {
		return state.Record{}, false, s.readErr
	}
	return s.Store.Read(ctx, scope)
}

func TestOnlyDistinctLiveAutoPinnedRoutesCommitDwell(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		for _, rollout := range []contract.RolloutState{contract.RolloutLive, contract.RolloutShadow} {
			t.Run(string(engine)+"/"+string(rollout), func(t *testing.T) {
				row := autoCase(t)
				row.Given.Catalog.Value.Rollout = &contract.Rollout{Engine: engine, State: rollout}
				row.Given.Catalog.Value.RoutingEngine = nil
				d, req, mem := autoSetup(t, row)
				store := &countRouteStore{Store: mem}
				d.Store = store
				f := New(d, Options{})
				first := routeOK(t, f, req)
				if store.begins != 1 || store.commits != 1 {
					t.Fatalf("ask calls: %+v", store)
				}
				autoSuccess(t, f, first, "route-small")
				liveAuto := engine == contract.RolloutAuto && rollout == contract.RolloutLive
				req = nextAuto(t, req, 2, "continuation")
				store.begins, store.commits, store.reads = 0, 0, 0
				reply := routeOK(t, f, req)
				// Shadow already restages to the rendered alias; it needs no extra commit.
				if store.begins != 1 || store.reads != 0 || (store.commits == 1) != (liveAuto || rollout == contract.RolloutShadow) || store.commits > 1 {
					t.Fatalf("pinned calls: %+v", store)
				}
				if liveAuto {
					if value(reply.Model) != "route-small" || autoRead(t, mem, req).Vote.Dwell != 1 {
						t.Fatalf("pinned selection did not count dwell before settlement: %+v", reply)
					}
					retry := req
					retry.AttemptID = round7Winner
					routeOK(t, f, retry)
					autoSuccess(t, f, reply, "route-small")
					if got := autoRead(t, mem, req).Vote.Dwell; got != 1 {
						t.Fatalf("retry or success counted dwell again: %d", got)
					}
				}
			})
		}
	}
}

func TestAutoShadowConflictStagesAlongsideKnownTable(t *testing.T) {
	for _, newer := range []bool{false, true} {
		t.Run(fmt.Sprintf("newer_table=%t", newer), func(t *testing.T) {
			row := autoCase(t)
			row.Given.Catalog.Value.Rollout = &contract.Rollout{Engine: contract.RolloutAuto, State: contract.RolloutShadow}
			row.Given.Catalog.Value.RoutingEngine = nil
			d, req, mem := autoSetup(t, row)
			req.RequestedModel = "router/pin-high"
			req.AllowedModels = append(req.AllowedModels, req.RequestedModel)
			const older = "018bcfe5-6800-7000-8000-000000000097"
			p := contract.Pending{M: "route-small", E: "low", D: "mock-a", P: "mock-a", Own: new(false), PT: true,
				Seq: 1, C: 1, Exp: uint64(fixedClock().Add(time.Hour).UnixMilli())} // #nosec G115 -- Positive fixture time.
			mem.Put(scopeOf(req), state.Record{N: new(uint64(1)), Ver: new(uint64(1)), Pend: map[string]contract.Pending{older: p}}, time.Hour)
			winner := state.Record{Ver: new(uint64(10))}
			if newer {
				later := p
				later.Seq = 3
				winner.N = new(uint64(3))
				winner.Pend = map[string]contract.Pending{older: p, round7Winner: later}
			}
			store := &competeOnce{competingStore: competingStore{mem, winner}}
			d.Store = store
			f := New(d, Options{})
			reply := routeOK(t, f, req)
			r := autoRead(t, mem, req)
			staged, found := r.Pend[req.AttemptID]
			if !store.competed || reply.Model != nil || reply.Reason != contract.ReasonShadow || found == newer ||
				found && (!staged.PT || !staged.AutoShadow) || !r.Pend[older].PT || newer && !r.Pend[round7Winner].PT || r.Auto != nil {
				t.Fatalf("shadow conflict staged incorrectly: reply=%+v pending=%+v", reply, r.Pend)
			}
			result, err := mem.Settle(t.Context(), scopeOf(req), state.SettleInput{AttemptID: older, Kind: contract.OutcomeSuccess,
				Served: &state.ServedRoute{Model: "route-small", Domain: "mock-a", Provider: "mock-a", Known: true},
				Usage:  &contract.Usage{Input: 10}, ScopeTTL: time.Hour})
			if err != nil || !result.Applied || autoRead(t, mem, req).Vote.M != 1 {
				t.Fatalf("older Table success did not learn: %+v, %v", result, err)
			}
			autoSuccess(t, f, reply, "route-small")
			r = autoRead(t, mem, req)
			want := p.Seq
			if !newer {
				want = staged.Seq
			}
			if r.Pin.Seq != want {
				t.Fatalf("confirmed sequence = %d, want %d", r.Pin.Seq, want)
			}
		})
	}
}

func TestAutoPinnedDwellConflict(t *testing.T) {
	for _, tc := range []struct {
		name, fail                                string
		newer, retry, settleRetry, lose, fallback bool
		begins, commits                           int
		dwell                                     uint64
	}{
		{name: "primary success", begins: 1, commits: 2, dwell: 1},
		{name: "fallback changes checkpoint", fallback: true, begins: 1, commits: 1},
		{name: "overlapping exact retry", retry: true, begins: 2, commits: 2, dwell: 1},
		{name: "overlapping exact retry settles", retry: true, settleRetry: true, begins: 2, commits: 2, dwell: 1},
		{name: "retry read error", fail: "read", begins: 1, commits: 1},
		{name: "retry commit error", fail: "commit", begins: 1, commits: 2},
		{name: "second loss", lose: true, begins: 1, commits: 2},
		{name: "newer selection", newer: true, begins: 2, commits: 2, dwell: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := autoCase(t)
			if tc.fallback {
				cfg := row.Given.Catalog.Value
				cfg.Models["route-big"].Efforts["low"] = cfg.Models["route-small"].Efforts["low"]
				cfg.Extra["fallbacks"] = json.RawMessage(`{"route-small":["route-big"]}`)
			}
			d, req, mem := autoSetup(t, row)
			ask := req.AttemptID
			first := routeOK(t, New(d, Options{}), req)
			if tc.fallback && (len(first.Fallbacks) != 1 || first.Fallbacks[0].Model != "route-big") {
				t.Fatalf("opening ask did not offer the configured fallback: %+v", first)
			}
			req = nextAuto(t, req, 2, "continuation")
			overlap := req
			overlap.AttemptID = round7Winner
			if tc.newer {
				appendToolLoop(t, &overlap)
			}
			conflict := &beforeRestageStore{Store: mem}
			store := &countRouteStore{Store: conflict}
			if tc.fail == "read" {
				store.readErr = context.DeadlineExceeded
			}
			if tc.lose || tc.fail == "commit" {
				store.rejectCommit = 2
				if tc.fail != "" {
					store.commitErr = context.DeadlineExceeded
				}
			}
			d.Store = store
			f := New(d, Options{})
			conflict.before = func(ctx context.Context, scope [32]byte) error {
				attempt, model := ask, "route-small"
				if tc.newer || tc.retry {
					if _, err := f.Route(ctx, overlap); err != nil || !tc.settleRetry {
						return err
					}
					attempt = overlap.AttemptID
				}
				if tc.fallback {
					model = "route-big"
				}
				applied, err := mem.Settle(ctx, scope, state.SettleInput{AttemptID: attempt, Kind: contract.OutcomeSuccess,
					Served: &state.ServedRoute{Model: model, Domain: "mock-a", Provider: "mock-a", Known: true, Own: new(false)}, ScopeTTL: time.Hour})
				if err == nil && !applied.Applied {
					return errors.New("intervening primary success did not apply")
				}
				return err
			}
			reply, err := f.Route(t.Context(), req)
			if tc.fail != "" {
				if !errors.Is(err, ErrUnavailable) || store.reads != 1 || store.commits != tc.commits {
					t.Fatalf("retry %s: reply=%+v err=%v calls=%+v", tc.fail, reply, err, store)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			r := autoRead(t, mem, req)
			wantVote := "route-small"
			if tc.fallback {
				wantVote = "route-big"
			}
			if value(reply.Model) != "route-small" || reply.Reason != contract.ReasonPinned || r.Vote.Dwell != tc.dwell || r.Vote.Route.Model != wantVote || r.Vote.From != 1 ||
				store.begins != tc.begins || store.commits != tc.commits || store.reads != 1 || r.Run.Seq != uint64(tc.begins+1) { // #nosec G115 -- Positive test counts.
				t.Fatalf("reply=%+v vote=%+v pair=%+v run=%+v calls=%+v", reply, r.Vote, r.Vote.Route, r.Run, store)
			}
		})
	}
}

func TestAutoBusyAskRetryKeepsSelectedHistory(t *testing.T) {
	row := autoCase(t)
	cfg := row.Given.Catalog.Value
	for alias, model := range cfg.Models {
		model.Provider, model.Domain = "mock-a", new(contract.CatalogName("mock-a"))
		cfg.Models[alias] = model
	}
	cfg.Models["route-big"].Efforts["low"] = cfg.Models["route-small"].Efforts["low"]
	cfg.Models["route-big"].Extra["requiresOwnHistory"] = json.RawMessage(`true`)
	cfg.Extra["fallbacks"] = json.RawMessage(`{"route-small":["route-big"]}`)
	d, req, mem := autoSetup(t, row, `{"active":"ollama","deadlineMs":5,"timeoutMs":1500}`)
	release := make(chan struct{})
	d.Raters = raterFunc(func(ctx context.Context, _ rating.Request) (contract.ClassifierRating, error) {
		select {
		case <-release:
			return *row.Given.Classifier.Rating, nil
		case <-ctx.Done():
			return contract.ClassifierRating{}, ctx.Err()
		}
	})
	store := &beforeRestageStore{Store: mem}
	d.Store = store
	f := New(d, Options{})
	defer func() {
		close(release)
		if err := f.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	first := routeOK(t, f, req)
	if first.Model != nil || first.Reason != contract.ReasonClassifierUnavailable {
		t.Fatalf("wanted deadline passthrough: %+v", first)
	}
	autoSuccess(t, f, first, "route-small")
	if r := autoRead(t, mem, req); r.Lease == nil || r.Vote.M != 0 || r.Vote.Route != nil {
		t.Fatalf("wanted a held lease and no selected history: %+v", r.Vote)
	}
	req = nextAuto(t, req, 2, "escalation-unconsumed-new-ask")
	overlap := req
	overlap.AttemptID = round7Winner
	store.before = func(ctx context.Context, scope [32]byte) error {
		reply, err := f.Route(ctx, overlap)
		if err != nil {
			return err
		}
		if value(reply.Model) != "route-small" {
			return fmt.Errorf("retry did not serve the pinned pair: %q", value(reply.Model))
		}
		before, _, err := mem.Read(ctx, scope)
		if err != nil {
			return err
		}
		if !value(before.Run.Own) {
			return errors.New("retry did not stage conservative fallback ownership")
		}
		s, err := mem.Settle(ctx, scope, state.SettleInput{AttemptID: overlap.AttemptID, Kind: contract.OutcomeSuccess,
			Served: &state.ServedRoute{Model: "route-small", Domain: "mock-a", Provider: "mock-a", Known: true, Own: new(false)}, ScopeTTL: time.Hour})
		if err == nil && !s.Applied {
			return errors.New("exact retry success did not apply")
		}
		return err
	}
	reply := routeOK(t, f, req)
	r := autoRead(t, mem, req)
	if value(reply.Model) != "route-small" || reply.Reason != contract.ReasonLeaseBusy || r.Vote.M != 1 || r.Vote.Dwell != 0 || r.Pin.Seq != 3 || value(r.Run.Own) {
		t.Fatalf("busy ask lost history or counted dwell twice: reply=%+v vote=%+v pin=%+v", reply, r.Vote, r.Pin)
	}
}

func TestRestageDwellAfterRetrySettles(t *testing.T) {
	pair := contract.VoteRoute{Model: "a", Effort: "low"}
	prior := state.BeginResult{CountDwell: true, Seq: 2, Record: state.Record{Vote: &contract.Vote{Route: &pair, From: 1}}}
	selected := contract.Pending{M: "a", E: "low", D: "d", P: "p"}
	for _, tc := range []struct {
		name                         string
		priorSeq                     uint64
		pinSeq                       uint64
		changedDwell, differentModel bool
		want                         bool
	}{
		{name: "same-pair retry success", priorSeq: 2, pinSeq: 3, want: true},
		{name: "newer confirmation of another model", priorSeq: 2, pinSeq: 3, differentModel: true},
		{name: "original no longer pending", pinSeq: 3},
		{name: "original success", priorSeq: 2, pinSeq: 2},
		{name: "checkpoint already changed", priorSeq: 2, pinSeq: 3, changedDwell: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := *prior.Record.Vote
			if tc.changedDwell {
				v.Dwell++
			}
			retry := state.BeginResult{PriorAttemptSeq: tc.priorSeq, Retry: true, Record: state.Record{
				Vote: &v, Pin: &contract.Pin{M: selected.M, E: selected.E, D: selected.D, P: selected.P, Seq: tc.pinSeq},
			}}
			if tc.differentModel {
				retry.Record.Pin.M = "b"
			}
			if got := retryDwell(prior, retry, selected); got != tc.want {
				t.Fatalf("retry dwell = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestAutoRestagedContinuationDwell(t *testing.T) {
	for _, tc := range []struct {
		name     string
		want     string
		outcome  contract.OutcomeKind
		reported string
		overlap  bool
	}{
		{name: "uncontested replacement", want: "route-big"},
		{name: "uncontested passthrough"},
		{name: "primary success then replacement", want: "route-big", outcome: contract.OutcomeSuccess, reported: "route-small"},
		{name: "primary success then passthrough", outcome: contract.OutcomeSuccess, reported: "route-small"},
		{name: "fallback success then replacement", want: "route-other", outcome: contract.OutcomeSuccess, reported: "route-big"},
		{name: "rejected proposal then passthrough", outcome: contract.OutcomeApplyRejected},
		{name: "overlapping retry chooses replacement first", want: "route-big", overlap: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := autoCase(t)
			if tc.reported == "route-big" {
				// Admit a third route to the same open loop.
				other := row.Given.Catalog.Value.Models["route-other"]
				other.Provider, other.Domain = "mock-a", new(contract.CatalogName("mock-a"))
				other.Extra["capability"] = json.RawMessage(`{"medium":3}`)
				row.Given.Catalog.Value.Models["route-other"] = other
			}
			d, req, mem := autoSetup(t, row)
			f := New(d, Options{})
			ask := req.AttemptID
			routeOK(t, f, req)
			if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-small"), time.Minute); err != nil {
				t.Fatal(err)
			}
			req = nextAuto(t, req, 2, "continuation")
			wantVote, from := tc.want, uint64(len(req.Request.Messages))
			switch tc.want {
			case "":
				req.AllowedModels = []string{"route-small"}
				wantVote, from = "route-small", 1
			case "route-other":
				req.AllowedModels = []string{"route-other"}
			}
			if tc.outcome != "" || tc.overlap {
				store := &beforeRestageStore{Store: mem}
				d.Store = store
				f = New(d, Options{})
				store.before = func(ctx context.Context, scope [32]byte) error {
					if tc.overlap {
						retry := req
						retry.AttemptID = round7Winner
						rep, err := f.Route(ctx, retry)
						if err != nil {
							return err
						}
						if value(rep.Model) != tc.want {
							return fmt.Errorf("overlapping retry selected %q", value(rep.Model))
						}
						return nil
					}
					applied, err := mem.Settle(ctx, scope, state.SettleInput{AttemptID: ask, Kind: tc.outcome,
						Served: &state.ServedRoute{Model: tc.reported, Domain: "mock-a", Provider: "mock-a", Known: true, Own: new(false)}, ScopeTTL: time.Hour})
					if err == nil && !applied.Applied {
						return errors.New("injected outcome did not apply")
					}
					return err
				}
			}
			for id := 2; id <= 3; id++ {
				req.AttemptID = fmt.Sprintf("018bcfe5-6800-7000-8000-%012x", id)
				reply := routeOK(t, f, req)
				r := autoRead(t, mem, req)
				if value(reply.Model) != tc.want || r.Vote.Route.Model != wantVote || r.Vote.From != from || r.Vote.Dwell != 0 {
					t.Fatalf("attempt %d: selected=%q vote=%+v route=%+v", id, value(reply.Model), r.Vote, r.Vote.Route)
				}
			}
		})
	}
}

func TestAutoRetryHeldRouteRestages(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict=%t", conflict), func(t *testing.T) {
			d, req, mem := autoSetup(t, autoCase(t))
			req.AllowedModels = []string{"route-small"}
			f := New(d, Options{})
			if reply := routeOK(t, f, req); value(reply.Model) != "route-small" {
				t.Fatalf("opening reply: %+v", reply)
			}
			if conflict {
				// Same-lineage winner; its route was admitted before the hold.
				winner := autoRead(t, mem, req)
				winner.Ver = new(uint64(20))
				mem = state.NewMemory(fixedClock)
				d.Store = &competeOnce{competingStore: competingStore{mem, winner}}
				f = New(d, Options{})
			}
			if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-small"), time.Minute); err != nil {
				t.Fatal(err)
			}
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
			req.AllowedModels = []string{"route-small", "route-other"}
			reply := routeOK(t, f, req)
			r := autoRead(t, mem, req)
			p := r.Pend[req.AttemptID]
			if value(reply.Model) != "route-other" || reply.Reason != contract.ReasonHold || p.M != "route-other" || p.PT || p.V != nil || p.A == nil || p.A.Accept != nil || p.A.Change != nil || r.Vote.T != 1 {
				t.Fatalf("held-retry restage: %+v, %+v, clock=%d", reply, p, r.Vote.T)
			}
		})
	}
}

func TestAutoContinuationRetainsExpiredRun(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%t", held), func(t *testing.T) {
			row := autoCase(t)
			d, req, _ := autoSetup(t, row)
			now := fixedClock()
			d.Now = func() time.Time { return now }
			mem := state.NewMemory(d.Now)
			d.Store = mem
			req.AllowedModels = []string{"route-other"}
			f := New(d, Options{})
			if reply := routeOK(t, f, req); value(reply.Model) != "route-other" {
				t.Fatalf("opening reply: %+v", reply)
			}
			if err := f.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			now = now.Add(11 * time.Minute)
			if held {
				if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-other"), time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			req = nextAuto(t, req, 2, "continuation")
			req.Request.Messages[1].Content = append(req.Request.Messages[1].Content, contract.Block{Type: "thinking", SignatureSHA256: new("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")})
			req.AllowedModels = []string{"route-small", "route-other"}
			reply, err := f.Route(t.Context(), req)
			p := autoRead(t, mem, req).Pend[req.AttemptID]
			if held {
				if !errors.Is(err, ErrUnavailable) || !p.PT || p.M != "route-small" {
					t.Fatalf("failed guard did not stage passthrough: reply %+v, pending %+v, err %v", reply, p, err)
				}
			} else if err != nil || value(reply.Model) != "route-other" || len(reply.History) != 0 || p.PT || p.M != "route-other" {
				t.Fatalf("expired run lost route or thinking: reply %+v, pending %+v, err %v", reply, p, err)
			}
		})
	}
}

func TestAutoLateReviewUsesSnapshotActivity(t *testing.T) {
	row := autoCase(t)
	row.Given.Catalog.Value.Policy = json.RawMessage(`{"reviewEveryRequests":2}`)
	row.Given.Catalog.Value.ActivityRouting = new(contract.ActivityRoutingOn)
	d, req, mem := autoSetup(t, row)
	var calls atomic.Int32
	d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		answer := *row.Given.Classifier.Rating
		if calls.Add(1) == 2 {
			answer.Act = contract.ActivityOps
			answer.Phase = contract.Nullable[contract.Phase]{Present: true, Value: &contract.Phase{Choice: contract.PhaseExecute, P: 1}}
		}
		return answer, nil
	})
	f := New(d, Options{})
	autoSuccess(t, f, routeOK(t, f, req), "route-small")
	req = nextAuto(t, req, 2, "continuation")
	req.Request.Messages[1].Content[0].Act = new(contract.ToolActivity("code"))
	review := routeOK(t, f, req)
	if review.Reason != contract.ReasonReview {
		t.Fatalf("review launch: %+v", review)
	}
	autoSuccess(t, f, review, "route-small")
	if err := f.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := autoRead(t, mem, req)
	if r.Rate == nil || r.Rate.T != nil || value(r.Rate.Obs) != 3 || r.Rate.Phase == nil || !r.Rate.Due || r.Vote.T != 1 {
		t.Fatalf("review answer did not retain snapshot without ticking: %+v, vote=%+v", r.Rate, r.Vote)
	}
	req.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	req.Request.Messages = append(req.Request.Messages,
		contract.Message{Role: "assistant", Content: []contract.Block{{Type: "tool_use", ID: new("toolu_docs"), Name: new("Edit"), Act: new(contract.ToolActivity("docs"))}}},
		contract.Message{Role: "user", Content: []contract.Block{{Type: "tool_result", ToolUseID: new("toolu_docs"), IsError: new(false), Text: new("Done.")}}})
	_ = routeOK(t, f, req)
	r = autoRead(t, mem, req)
	p := r.Pend[req.AttemptID]
	if bool(r.Rate.Due) || r.Vote.T != 2 || value(r.Auto.Act) != "docs" || value(r.Auto.BE) || p.R != nil || p.V == nil || p.V.N != 2 || p.V.K != 2 {
		t.Fatalf("consuming review mishandled snapshot activity, phase or vote: auto=%+v pending=%+v", r.Auto, p)
	}
}

func TestAutoInitializesFromKnownAliasEffort(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config json.RawMessage
		want   float64
	}{
		{"absent", nil, 0},
		{"explicit-none", json.RawMessage(`{"effort":"none"}`), 2},
		{"unsupported", json.RawMessage(`{"effort":"high"}`), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := autoCase(t)
			small := row.Given.Catalog.Value.Models["route-small"]
			small.Efforts[contract.EffortNone] = json.RawMessage(`{}`)
			small.Extra["capability"] = json.RawMessage(`{"low":1,"none":2}`)
			d, req, mem := autoSetup(t, row)
			// An unavailable classifier leaves the initial capability unacknowledged.
			d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
				return contract.ClassifierRating{}, errors.New("unavailable")
			})
			req.Request.OutputConfig = tc.config
			_ = routeOK(t, New(d, Options{}), req)
			r := autoRead(t, mem, req)
			if got := value(r.Auto.RoutedDemand); got != tc.want {
				t.Fatalf("initialized routed demand=%g; want %g", got, tc.want)
			}
		})
	}
}

func TestAutoAliasSettlementUsesStagedRollout(t *testing.T) {
	for _, shadow := range []bool{false, true} {
		t.Run(fmt.Sprintf("shadow=%t", shadow), func(t *testing.T) {
			row := autoCase(t)
			if shadow {
				row.Given.Catalog.Value.Rollout.State = contract.RolloutShadow
			}
			d, req, mem := autoSetup(t, row)
			if !shadow {
				req.AllowedModels = []string{"router/auto"} // No eligible Auto route.
			}
			reply := routeOK(t, New(d, Options{}), req)
			r := autoRead(t, mem, req)
			if !r.Pend[req.AttemptID].PT || r.Pin != nil || r.Vote.M != 0 || r.Vote.Route != nil {
				t.Fatalf("passthrough installed a proposal: %+v", r)
			}
			row.Given.Catalog.Value.Rollout.State = contract.RolloutShadow
			if shadow {
				row.Given.Catalog.Value.Rollout.State = contract.RolloutLive
			}
			d.Catalogs = fixtureCatalog(t, row)
			autoSuccess(t, New(d, Options{}), reply, "route-small")
			r = autoRead(t, mem, req)
			if (r.Vote.M == 1) != shadow || (len(r.Vote.L) == 1) != shadow || (r.Vote.Route != nil) != shadow ||
				(value(r.Auto.Demand) == 1) != shadow || r.Auto.Mode.Value != nil || len(r.Cache) != 1 {
				t.Fatalf("wrong alias learning after reload: vote=%+v demand=%d cache=%v", r.Vote, value(r.Auto.Demand), r.Cache)
			}
		})
	}
}

func TestAutoShadowEscalationBecomesLiveHeadroom(t *testing.T) {
	row := autoCase(t)
	row.Given.Catalog.Value.Rollout.State = contract.RolloutShadow
	d, req, mem := autoSetup(t, row)
	f := New(d, Options{})
	first := routeOK(t, f, req)
	autoSuccess(t, f, first, "route-small")
	r := autoRead(t, mem, req)
	if first.Model != nil || first.Reason != contract.ReasonShadow || value(r.Auto.Demand) != 1 || len(r.Vote.L) != 1 || r.Auto.Cat.Value != nil {
		t.Fatalf("shadow ask failed to accumulate demand/vote or acknowledged proposal: %+v %+v", first, r)
	}
	req = nextAuto(t, req, 2, "escalation-unconsumed-new-ask")
	shadow := routeOK(t, f, req)
	r = autoRead(t, mem, req)
	p := r.Pend[req.AttemptID]
	if shadow.Model != nil || shadow.Reason != contract.ReasonShadow || !p.PT || p.M != "route-small" || p.A != nil || r.Auto.EP.Value != nil || !value(r.Auto.Headroom) || value(r.Auto.Demand) != 2 {
		t.Fatalf("shadow stronger proposal leaked route acknowledgement: %+v %+v %+v", shadow, p, r.Auto)
	}
	autoSuccess(t, f, shadow, "route-small")
	if r = autoRead(t, mem, req); r.Pin.M != "route-small" || !value(r.Auto.Headroom) || value(r.Auto.RoutedDemand) != 1 {
		t.Fatalf("alias success acknowledged unserved proposal: %+v", r)
	}
	row.Given.Catalog.Value.Rollout.State = contract.RolloutLive
	d.Catalogs = fixtureCatalog(t, row)
	f = New(d, Options{})
	req.AttemptID = "018bcfe5-6800-7000-8000-000000000003"
	req.Request.Messages = append(req.Request.Messages,
		contract.Message{Role: "assistant", Content: []contract.Block{{Type: "text", Text: new("Response.")}}},
		contract.Message{Role: "user", Content: []contract.Block{{Type: "text", Text: new("Continue the task.")}}})
	live := routeOK(t, f, req)
	r = autoRead(t, mem, req)
	if value(live.Model) != "route-big" || r.Vote.T != 3 || r.Auto.EP.Value != nil || value(r.Pend[req.AttemptID].A.Esc) != 3 || value(r.Auto.Headroom) || value(r.Auto.Demand) != 2 {
		t.Fatalf("live rollout did not retry shadow headroom: %+v %+v", live, r)
	}
	if err := f.Outcome(t.Context(), contract.Outcome{Receipt: live.Receipt, Kind: contract.OutcomeFailure}); err != nil {
		t.Fatal(err)
	}
	if r = autoRead(t, mem, req); r.Pin != nil || value(r.Auto.EP.Value) != 3 {
		t.Fatal("failed live selection did not restore its escalation marker")
	}
}

func TestAutoShadowKeywordSettlesAliasNotTemporaryPin(t *testing.T) {
	row := autoCase(t)
	row.Given.Catalog.Value.Rollout.State = contract.RolloutShadow
	d, req, mem := autoSetup(t, row)
	req.Request.Messages[0].Content[0].Text = new("maxthink Solve this.")
	f := New(d, Options{})
	reply := routeOK(t, f, req)
	r := autoRead(t, mem, req)
	p := r.Pend[req.AttemptID]
	if reply.Model != nil || reply.Reason != contract.ReasonShadow || !p.PT || p.M != "route-small" || p.A != nil || r.Auto.Tmp.Value == nil || r.Vote.T != 0 {
		t.Fatalf("shadow keyword did not stage only alias: %+v, %+v, %+v", reply, p, r)
	}
	autoSuccess(t, f, reply, "route-small")
	r = autoRead(t, mem, req)
	if r.Pin == nil || r.Pin.M != "route-small" || r.Auto.Tmp.Value.Pin != nil {
		t.Fatalf("shadow keyword success wrote the temporary pin: %+v", r)
	}
}

func TestAutoExplicitContinuationUsesRunDomain(t *testing.T) {
	row := autoCase(t)
	row.Given.Catalog.Value.AliasDefaults["router/pin-high"] = "route-other"
	row.Given.Catalog.Value.Models["route-other"].Extra["capability"] = json.RawMessage(`{"medium":3}`)
	d, req, mem := autoSetup(t, row)
	f := New(d, Options{})
	autoSuccess(t, f, routeOK(t, f, req), "route-small")
	req = nextAuto(t, req, 2, "classifier-unavailable-eligible-pin")
	req.AllowedModels = []string{"route-other"}
	if reply := routeOK(t, f, req); value(reply.Model) != "route-other" {
		t.Fatalf("new ask did not open B: %+v", reply)
	}
	appendToolLoop(t, &req)
	req.AttemptID, req.RequestedModel = round7Continuation, "router/pin-high"
	req.AllowedModels = []string{"route-big", "route-other"}
	reply := routeOK(t, f, req)
	r := autoRead(t, mem, req)
	if value(reply.Model) != "route-other" || reply.Reason != contract.ReasonPinModel || r.Pin.M != "route-other" || r.Pin.Seq != 2 || r.Pend[req.AttemptID].PT {
		t.Fatalf("explicit continuation lost B or changed automatic pin: %+v, %+v", reply, r)
	}
}

func TestAutoRebuildsFallbackAfterSettlement(t *testing.T) {
	for _, name := range []string{"automatic retry", "keyword retry", "keyword continuation"} {
		t.Run(name, func(t *testing.T) {
			row := autoCase(t)
			cfg := row.Given.Catalog.Value
			cfg.Models["route-big"].Efforts["low"] = cfg.Models["route-small"].Efforts["low"]
			cfg.Extra["fallbacks"] = json.RawMessage(`{"route-small":["route-big"]}`)
			d, req, _ := autoSetup(t, row)
			if name != "automatic retry" {
				req.Request.Messages[0].Content[0].Text = new("nothink Summarize the example.")
			}
			f := New(d, Options{})
			assertFallback := func(reply contract.RouteReply) {
				t.Helper()
				if value(reply.Model) != "route-small" || len(reply.Fallbacks) != 1 || reply.Fallbacks[0].Model != "route-big" {
					t.Fatalf("reply did not retain eligible fallback: %+v", reply)
				}
			}
			first := routeOK(t, f, req)
			assertFallback(first)
			autoSuccess(t, f, first, "route-small")
			if name == "keyword continuation" {
				continuation := loadCase(t, "continuation").Expect.Projection.Request.Messages
				req.Request.Messages = append(req.Request.Messages, continuation[1:]...)
			}
			req.AttemptID = round7Continuation
			assertFallback(routeOK(t, f, req))
		})
	}
}

func TestAutoCompactionDiscardsReviewBoundary(t *testing.T) {
	row := autoCase(t)
	row.Given.Catalog.Value.ActivityRouting = new(contract.ActivityRoutingOn)
	d, req, mem := autoSetup(t, row)
	old := loadCase(t, "late-rating").Given.State
	old.N = new(uint64(9))
	old.Lin.C = 40
	old.Rate.T, old.Rate.Obs, old.Rate.Due = nil, new(uint64(40)), false
	old.Auto = &contract.AutoState{Demand: new(uint8(1)), Act: new("ops")}
	mem.Put(scopeOf(req), *old, time.Hour)
	d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		return contract.ClassifierRating{}, errors.New("stub unavailable")
	})
	f := New(d, Options{})
	_ = routeOK(t, f, req)
	req = nextAuto(t, req, 2, "continuation")
	req.Request.Messages[1].Content[0].Act = new(contract.ToolActivity("code"))
	_ = routeOK(t, f, req)
	if got := value(autoRead(t, mem, req).Auto.Act); got != "code" {
		t.Fatalf("compacted review boundary hid the code edit: activity %q", got)
	}
}

func TestAutoStaleConflictKeepsAutomaticPin(t *testing.T) {
	d, req, mem := autoSetup(t, autoCase(t))
	f := New(d, Options{})
	autoSuccess(t, f, routeOK(t, f, req), "route-small")
	keyword := nextAuto(t, req, 2, "classifier-unavailable-keyword")
	keyword.Request.Messages[2].Content[0].Text = new("maxthink Solve this.")
	autoSuccess(t, f, routeOK(t, f, keyword), "route-big")
	winner := autoRead(t, mem, keyword)
	if winner.Auto.Tmp.Value.Pin.M != "route-big" || winner.Pin.M != "route-small" {
		t.Fatal("fixture did not establish separate temporary and automatic pins")
	}
	mem = state.NewMemory(fixedClock)
	d.Store = &competeOnce{competingStore: competingStore{mem, winner}}
	req.AttemptID = round7Continuation
	reply := routeOK(t, New(d, Options{}), req)
	r := autoRead(t, mem, req)
	if value(reply.Model) != "route-small" || reply.Reason != contract.ReasonConflictReused || r.Pend[req.AttemptID].Seq != 0 {
		t.Fatalf("stale conflict borrowed the newer lineage's temporary pin or staged a route: %+v, %+v", reply, r)
	}
}

func TestAutoOpeningRecoveryDoesNotApplyExplicitPin(t *testing.T) {
	d, req, _ := autoSetup(t, autoCase(t))
	f := New(d, Options{})
	autoSuccess(t, f, routeOK(t, f, req), "route-small")
	req = nextAuto(t, req, 2, "continuation")
	// A projection can retain the count's prefix after editing only its last
	// message. First establish a longer lineage, then compact it.
	_ = routeOK(t, f, nextAuto(t, req, 3, "escalation"))
	req.RequestedModel = "router/pin-high"
	reply := routeOK(t, f, req)
	if reply.Model != nil || reply.Reason != contract.ReasonLineageReset {
		t.Fatalf("explicit pin displaced the alias-default repair: %+v", reply)
	}
	assertThinkingOff(t, reply)
}

func TestAutoSettledPinWithoutAllowedCandidates(t *testing.T) {
	for _, continuation := range []bool{false, true} {
		t.Run(fmt.Sprintf("continuation=%t", continuation), func(t *testing.T) {
			d, req, mem := autoSetup(t, autoCase(t))
			f := New(d, Options{})
			autoSuccess(t, f, routeOK(t, f, req), "route-small")
			if continuation {
				req = nextAuto(t, req, 2, "continuation")
			}
			req.AttemptID, req.AllowedModels = round7Continuation, []string{"router/auto"}
			reply := routeOK(t, f, req)
			r := autoRead(t, mem, req)
			if reply.Model != nil || reply.Reason != contract.ReasonGateRejected || !r.Pend[req.AttemptID].PT || r.Vote.T != 1 || len(r.Vote.L) != 1 {
				t.Fatalf("empty settled retry: %+v vote=%+v", reply, r.Vote)
			}
		})
	}
}

// Pause the first caller after Begin publishes its entry. The second caller
// must see the complete route without waiting for the first caller's restage.
type pauseAutoBegin struct {
	state.Store
	attempt         string
	staged, release chan struct{}
}

func (s pauseAutoBegin) Begin(ctx context.Context, scope [32]byte, in state.BeginInput) (state.BeginResult, error) {
	res, err := s.Store.Begin(ctx, scope, in)
	if in.AttemptID == s.attempt && !in.ConflictRetry && err == nil {
		close(s.staged)
		select {
		case <-s.release:
		case <-ctx.Done():
			return res, ctx.Err()
		}
	}
	return res, err
}

func TestAutoConcurrentSettledRetriesKeepFallback(t *testing.T) {
	row := autoCase(t)
	cfg := row.Given.Catalog.Value
	cfg.Models["route-big"].Efforts["low"] = cfg.Models["route-small"].Efforts["low"]
	cfg.Extra["fallbacks"] = json.RawMessage(`{"route-small":["route-big"]}`)
	d, req, mem := autoSetup(t, row)
	f := New(d, Options{})
	autoSuccess(t, f, routeOK(t, f, req), "route-small")
	a := req
	a.AttemptID = round7Continuation
	s := pauseAutoBegin{Store: mem, attempt: a.AttemptID, staged: make(chan struct{}), release: make(chan struct{})}
	d.Store = s
	f = New(d, Options{StoreTimeout: time.Second, Budget: 3 * time.Second})
	type result struct {
		reply contract.RouteReply
		err   error
	}
	done := make(chan result, 1)
	go func() { reply, err := f.Route(t.Context(), a); done <- result{reply, err} }()
	select {
	case <-s.staged:
	case r := <-done:
		t.Fatalf("first retry never published: %v", r.err)
	}
	b := req
	b.AttemptID = round7Winner
	second, err := f.Route(t.Context(), b)
	close(s.release)
	first := <-done
	for i, r := range []result{first, {second, err}} {
		if r.err != nil || len(r.reply.Fallbacks) != 1 || r.reply.Fallbacks[0].Model != "route-big" {
			t.Errorf("retry %d copied incomplete route: %+v, %v", i, r.reply, r.err)
		}
	}
}

func TestExpiredRunStagesFallbackInBegin(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutAuto, contract.RolloutTable} {
		t.Run(string(engine), func(t *testing.T) {
			row := autoCase(t)
			cfg := &row.Given.Catalog.Value
			cfg.Rollout.Engine = engine
			cfg.RoutingEngine = new(contract.RoutingEngine(engine))
			other := cfg.Models["route-other"]
			other.ID, other.GatewayModel = "run-fallback", "run-fallback"
			cfg.Models["run-fallback"] = other
			cfg.CandidateOrder = append(cfg.CandidateOrder, "run-fallback")
			cfg.Extra["fallbacks"] = json.RawMessage(`{"route-other":["run-fallback"]}`)
			d, req, mem := autoSetup(t, row)
			h := state.Record{}
			view, err := protocol.View(req.Request)
			if err != nil {
				t.Fatal(err)
			}
			count, hash := turn.Lineage(view)
			messageCount := uint64(count) // #nosec G115 -- turn.Lineage returns len(view.Messages).
			h.Lin = &contract.Lineage{C: messageCount, H: hash, Turn: "new_ask"}
			h.Run = &contract.DomainRun{D: "mock-b", P: "mock-b", Own: new(false), O: messageCount, M: "route-other", E: "medium"}
			mem.Put(scopeOf(req), h, time.Hour)
			req = nextAuto(t, req, 2, "continuation")
			req.AllowedModels = []string{"route-small", "route-other", "run-fallback"}
			st := &countingStore{Store: mem}
			d.Store = st
			reply, err := New(d, Options{}).Route(t.Context(), req)
			pending := autoRead(t, mem, req).Pend[req.AttemptID]
			wantCommits := 0
			if engine == contract.RolloutAuto {
				wantCommits = 1
			}
			if err != nil || st.commits != wantCommits || st.lastBegin.Pending == nil || value(st.lastBegin.Pending.FB).M != "run-fallback" || value(reply.Model) != "route-other" || len(reply.Fallbacks) != 1 || value(pending.FB).M != "run-fallback" {
				t.Fatalf("run fallback not staged atomically: commits=%d, reply=%+v, pending=%+v, err=%v", st.commits, reply, pending, err)
			}
		})
	}
}

func TestConflictInheritsEngineSwitchNewAskWithoutOldRun(t *testing.T) {
	row := autoCase(t)
	row.Given.Catalog.Value.Policy = json.RawMessage(`{"reviewEveryRequests":2}`)
	row.Given.Catalog.Value.RoutingEngine = nil
	row.Given.Catalog.Value.Rollout.Engine = contract.RolloutTable
	d, req, mem := autoSetup(t, row)
	f := New(d, Options{})
	autoSuccess(t, f, routeOK(t, f, req), "route-small")
	old := autoRead(t, mem, req)
	req = nextAuto(t, req, 2, "continuation")
	req.AllowedModels = append(req.AllowedModels, "route-other")

	// Stage the concurrent request using the new engine before the old
	// engine's review commits, both beginning with the same stored run.
	row.Given.Catalog.Value.Rollout.Engine = contract.RolloutAuto
	winnerDeps := d
	winnerDeps.Catalogs = fixtureCatalog(t, row)
	winnerMem := state.NewMemory(fixedClock)
	winnerMem.Put(scopeOf(req), old, time.Hour)
	winnerDeps.Store = winnerMem
	winnerReq := req
	winnerReq.AttemptID, winnerReq.AllowedModels = round7Winner, []string{"route-other"}
	if reply := routeOK(t, New(winnerDeps, Options{}), winnerReq); value(reply.Model) != "route-other" {
		t.Fatalf("engine-switch winner did not open another domain: %+v", reply)
	}
	winner := autoRead(t, winnerMem, winnerReq)
	d.Store = &competeOnce{competingStore: competingStore{mem, winner}}
	reply, err := New(d, Options{}).Route(t.Context(), req)
	if err != nil || value(reply.Model) != "route-other" || reply.Reason != contract.ReasonConflictReused {
		t.Fatalf("conflict did not reuse the winner outside the old run: %+v, %v", reply, err)
	}
}

func TestAutoCompactedKeywordRetryStripsAgain(t *testing.T) {
	d, req, _ := autoSetup(t, autoCase(t))
	f := New(d, Options{})
	autoSuccess(t, f, routeOK(t, f, req), "route-small")
	_ = routeOK(t, f, nextAuto(t, req, 3, "escalation"))
	req = nextAuto(t, req, 2, "continuation")
	last := &req.Request.Messages[len(req.Request.Messages)-1]
	last.Content = append(last.Content, contract.Block{Type: "text", Text: new("maxthink Finish the check.")})
	assertStrip := func(reply contract.RouteReply) {
		t.Helper()
		for _, op := range reply.History {
			if op.Op == contract.HistoryStripKeyword && value(op.Keyword) == "maxthink" {
				return
			}
		}
		t.Fatalf("missing strip_keyword: %+v", reply)
	}
	assertStrip(routeOK(t, f, req))
	req.AttemptID = round7Continuation
	assertStrip(routeOK(t, f, req))
}

func TestAutoPhaseHistoryAtSelection(t *testing.T) {
	row := autoCase(t)
	row.Given.Catalog.Value.Policy = json.RawMessage(`{"adaptiveEconomics":true,"reviewEveryRequests":0}`)
	rating := row.Given.Classifier.Rating
	rating.Act = contract.ActivityUncertain
	rating.Phase = contract.Nullable[contract.Phase]{Present: true, Value: &contract.Phase{Choice: contract.PhaseExecute, P: .6}}
	deps, req, m := autoSetup(t, row)
	f := New(deps, Options{})
	routeOK(t, f, req)
	if h := autoRead(t, m, req).Auto.Horizon; h == nil || h.Active != contract.PhaseExecute || h.Count != 1 {
		t.Fatalf("missing phase without activity: %+v", h)
	}
	rating.Phase.Value.P = .59
	req.AttemptID = "018bcfe5-6800-7000-8000-000000000002"
	req.Request.Messages = append(req.Request.Messages,
		contract.Message{Role: "assistant", Content: []contract.Block{{Type: "text", Text: new("Done.")}}},
		contract.Message{Role: "user", Content: []contract.Block{{Type: "text", Text: new("Another question.")}}})
	routeOK(t, f, req)
	if h := autoRead(t, m, req).Auto.Horizon; h == nil || h.Active != "" || h.Count != 0 || len(h.Samples[contract.PhaseExecute]) != 1 || h.Samples[contract.PhaseExecute][0] != 1 {
		t.Fatalf("accepted weak phase or lost previous sample: %+v", h)
	}
}
