package flow

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestScopedEffortMoveReplaysEarlierControls(t *testing.T) {
	for _, engine := range []contract.RolloutEngine{contract.RolloutTable, contract.RolloutAuto} {
		t.Run(string(engine), func(t *testing.T) {
			d, req, mem := setup(t, "new-ask")
			row := loadCase(t, "new-ask")
			row.Given.Catalog.Path = nil
			cfg := &row.Given.Catalog.Value
			m := cfg.Models["route-small"]
			m.ID, m.Provider = "claude-haiku-5-5", "anthropic"
			m.Efforts["low"] = json.RawMessage(`{"/output_config/effort":"low","/thinking":{"type":"adaptive","display":"omitted"}}`)
			m.Efforts["high"] = json.RawMessage(`{"/output_config/effort":"high","/thinking":{"type":"adaptive","display":"omitted"}}`)
			m.Extra["capability"] = json.RawMessage(`{"low":{"default":1},"high":{"default":3}}`)
			m.Extra["cache"] = json.RawMessage(`{"mode":"explicit","effortScope":"shared","writeMultiplier":{"5m":2,"1h":2}}`)
			m.Extra["input"], m.Extra["output"], m.Extra["cacheRead"] = json.RawMessage(`4`), json.RawMessage(`20`), json.RawMessage(`0.2`)
			cfg.Models["route-small"] = m
			cfg.Routes["high"] = contract.CatalogRoute{Model: "route-small", Effort: "high"}
			cfg.AliasDefaults["router/pin-high"] = "route-small"
			cfg.AliasDefaults["router/pin-low"] = "route-small"
			req.RequestedModel = "router/pin-low"
			cfg.Rollout = &contract.Rollout{Engine: engine, State: contract.RolloutLive}
			cfg.RoutingEngine = nil
			d.Catalogs = fixtureCatalog(t, row)
			req.AllowedModels = []string{"route-small"}
			req.Request.EffortBetaModels = []string{"route-small"}
			f := New(d, Options{})
			low := contract.EffortMessage{Before: 1, Effort: contract.EffortLow}
			first := routeOK(t, f, req)
			assertControls(t, first, []contract.EffortMessage{low})

			// No terminal outcome yet: a streaming reply is not confirmed by billing.
			req.AttemptID = req.AttemptID[:len(req.AttemptID)-1] + "9"
			req.Request.Messages = append(req.Request.Messages, effortText("assistant", "Done."), effortText("user", "Can you explain the tradeoff?"))
			req.RequestedModel = "router/pin-high"
			high := contract.EffortMessage{Before: 3, Effort: contract.EffortHigh}
			opening := routeOK(t, f, req)
			assertControls(t, opening, []contract.EffortMessage{low, high})
			if rec := autoRead(t, mem, req); len(rec.EffortChanges) != 2 {
				t.Fatalf("expected two staged controls, got %+v", rec.EffortChanges)
			}

			req.AttemptID = req.AttemptID[:len(req.AttemptID)-1] + "a"
			replay := routeOK(t, f, req)
			assertControls(t, replay, []contract.EffortMessage{low, high})
			if rec := autoRead(t, mem, req); len(rec.EffortChanges) != 2 || !rec.Pend[req.AttemptID].EffortBeta {
				t.Fatalf("retry duplicated a control or did not stage beta cache attribution: %+v", rec)
			}
			if err := f.Outcome(t.Context(), contract.Outcome{
				Kind: contract.OutcomeApplyRejected, Receipt: replay.Receipt, RejectCheck: new(6),
			}); err != nil {
				t.Fatal(err)
			}
			if rec := autoRead(t, mem, req); rec.EffortTurn != 3 || len(rec.EffortChanges) != 2 {
				t.Fatalf("rejected retry rolled back the original attempt's controls: %+v", rec)
			}

			// Settle the opening attempt with a new catalog that no longer enables beta.
			shared := m.Extra["cache"]
			m.Extra["cache"] = json.RawMessage(`{"effortScope":"separate"}`)
			reloaded := d
			reloaded.Catalogs = fixtureCatalog(t, row)
			m.Extra["cache"] = shared
			observeEffortRead(t, f, first, 100)
			observeEffortRead(t, New(reloaded, Options{}), opening, 1100)
			replayState := autoRead(t, mem, req)
			if cache := replayState.Cache; cache["anthropic/route-small//per-message"].Out != 1100 || len(cache) != 1 {
				t.Fatalf("beta request did not retain its staged cache identity after reload: %+v", cache)
			}
			lowOutput := contract.OutputIdentity("anthropic", "route-small", "low")
			highOutput := contract.OutputIdentity("anthropic", "route-small", "high")
			if replayState.Output[lowOutput].Out != 100 || replayState.Output[highOutput].Out != 1100 || len(replayState.Output) != 2 {
				t.Fatalf("replay did not retain output samples separately by effort: %+v", replayState.Output)
			}

			continuation := req
			continuation.AttemptID = req.AttemptID[:len(req.AttemptID)-1] + "d"
			continuation.RequestedModel = "router/pin-low"
			continuation.Request.Messages = append(slices.Clone(req.Request.Messages), effortToolResult("toolu_probe")...)
			view, err := protocol.View(continuation.Request)
			if err != nil {
				t.Fatal(err)
			}
			c, _ := d.Catalogs.Get(tenant)
			in := policy.Input{Catalog: c, View: view, Scope: autoRead(t, mem, req),
				AllowedModels: req.AllowedModels, RequestedModel: continuation.RequestedModel,
				Turn: turn.Continuation, Point: contract.ReasonReview, Now: fixedClock()}
			assertDeferredEffortCost(t, in)
			if engine == contract.RolloutAuto {
				m.Extra["autoUse"] = json.RawMessage(`{"balanced":"recovery"}`)
				in.Catalog, _ = fixtureCatalog(t, row).Get(tenant)
				move := policy.Selection{Alias: "route-small", Model: "route-small", Effort: contract.EffortLow, Domain: *m.Domain}
				decision := policy.Decision{Selected: &move}
				if replayEffort(in, decision) != "" {
					t.Fatal("ordinary Auto decision admitted a recovery-only move")
				}
				decision.AutoRecovery = true
				if replayEffort(in, decision) != contract.EffortHigh {
					t.Fatal("fresh Auto recovery lost the existing high effort replay")
				}
			}
			continued := routeOK(t, f, continuation)
			assertControls(t, continued, []contract.EffortMessage{low, high})
			if pending := autoRead(t, mem, continuation).Pend[continuation.AttemptID]; pending.E != "high" || !pending.EffortBeta {
				t.Fatalf("tool continuation did not stage the replayed high effort: %+v", pending)
			}
			observeEffortRead(t, f, continued, 1200)
			if samples := autoRead(t, mem, req).Output; samples[lowOutput].Out != 100 || samples[highOutput].Out != 1200 {
				t.Fatalf("deferred low proposal did not settle under replayed high effort: %+v", samples)
			}

			// An intervening turn sent through the legacy path must not
			// resurrect an older per-message effort on its tool continuation.
			req.AttemptID = req.AttemptID[:len(req.AttemptID)-1] + "b"
			req.Request.Messages = append(slices.Clone(continuation.Request.Messages), effortText("assistant", "Done."), effortText("user", "Do the next task."))
			req.Request.Thinking = json.RawMessage(`{"type":"disabled"}`)
			before := routeOK(t, f, req)
			rec := autoRead(t, mem, req)
			if len(before.EffortMessages) != 0 || len(before.Patch) == 0 || rec.EffortTurn != 0 || len(rec.EffortChanges) != 2 {
				t.Fatalf("non-adaptive turn did not stage legacy effort while retaining history: reply=%+v state=%+v", before, rec)
			}
			observeEffortRead(t, f, before, 1300)
			if cache := autoRead(t, mem, req).Cache; cache["anthropic/route-small//high"].Reads != 40 || len(cache) != 2 {
				t.Fatalf("legacy request overwrote the replay observation: %+v", cache)
			}
			req.AttemptID = req.AttemptID[:len(req.AttemptID)-1] + "c"
			req.Request.Thinking = nil
			req.Request.Messages = append(req.Request.Messages, effortToolResult("toolu_probe_next")...)
			after := routeOK(t, f, req)
			if len(after.EffortMessages) != 0 {
				t.Fatalf("legacy turn's tool result replayed prior controls: %+v", after.EffortMessages)
			}
		})
	}
}

func TestEffortReplayEscalationAndDueAdvice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		engine contract.RolloutEngine
		repeat bool
		active contract.Effort
		bigLow string
		want   string
	}{
		{"table skips collapsed tier and consumes after model move", contract.RolloutTable, true, contract.EffortLow, "0.5", "route-big"},
		{"table leaves collapsed tiers unconsumed", contract.RolloutTable, true, contract.EffortLow, "0.5", "route-small"},
		{"auto retains stronger incumbent", contract.RolloutAuto, true, contract.EffortLow, "0.5", "route-small"},
		{"auto moves to stronger replayed low pair", contract.RolloutAuto, true, contract.EffortLow, "2", "route-big"},
		{"auto acknowledges stronger replayed high pair", contract.RolloutAuto, true, contract.EffortHigh, "0.5", "route-big"},
		{"auto keeps stronger incumbent until the next ask", contract.RolloutAuto, false, contract.EffortLow, "0.5", "route-small"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := autoCase(t)
			cfg := &row.Given.Catalog.Value
			cfg.Rollout = &contract.Rollout{State: contract.RolloutLive, Engine: tc.engine}
			cfg.RoutingEngine = nil
			for group, id := range map[contract.CatalogName]contract.CatalogName{"route-small": "claude-haiku-5-5", "route-big": "claude-opus-5-5"} {
				m := cfg.Models[group]
				m.ID, m.Provider, m.Domain = id, "anthropic", new(contract.CatalogName("native"))
				m.Extra["cache"] = json.RawMessage(`{"effortScope":"shared"}`)
				m.Efforts["low"] = json.RawMessage(`{"/output_config/effort":"low","/thinking/type":"adaptive"}`)
				if group == "route-big" || tc.engine == contract.RolloutTable || tc.active == contract.EffortHigh {
					m.Efforts["high"] = json.RawMessage(`{"/output_config/effort":"high","/thinking/type":"adaptive"}`)
				}
				if group == "route-big" {
					m.Extra["capability"] = json.RawMessage(`{"low":` + tc.bigLow + `,"high":3}`)
				} else if tc.active == contract.EffortHigh {
					m.Extra["capability"] = json.RawMessage(`{"low":0,"high":1}`)
				}
				cfg.Models[group] = m
			}
			noDistinct := tc.engine == contract.RolloutTable && tc.want == "route-small"
			if tc.engine == contract.RolloutTable {
				cfg.Routes["medium"] = contract.CatalogRoute{Model: "route-small", Effort: "high"}
				if noDistinct {
					cfg.Routes["high"] = cfg.Routes["medium"]
				}
			}
			d, req, mem := autoSetup(t, row)
			req.Request.EffortBetaModels = []string{"route-small", "route-big"}
			req.AllowedModels = []string{"route-small"}
			f := New(d, Options{})
			controls := []contract.EffortMessage{{Before: 1, Effort: tc.active}}
			opened := routeOK(t, f, req)
			assertControls(t, opened, controls)
			autoSuccess(t, f, opened, "route-small")
			before := autoRead(t, mem, req)
			before.Rate = &contract.Rate{N: *before.N, K: 5, T: new(before.Vote.T), Tier: contract.TierHigh,
				Act: contract.ActivityCode, Conf: 1, P: contract.TierProbabilities{High: 1}, Due: true}
			if tc.repeat {
				// Unclocked late review advice can consume a fresh failure.
				before.Rate.T, before.Rate.Obs = nil, before.N
			}
			mem.Put(scopeOf(req), before, time.Hour)

			req.AttemptID = req.AttemptID[:len(req.AttemptID)-1] + "2"
			req.AllowedModels = append(req.AllowedModels, "route-big")
			if tc.repeat {
				for i, id := range []string{"toolu_fail", "toolu_edit", "toolu_retry"} {
					pair := effortToolResult(id)
					if i == 1 {
						pair[0].Content[0].Act = new(contract.ToolCode)
					} else {
						pair[1].Content[0].IsError = new(true)
						pair[1].Content[0].Text = new("sample command failed")
					}
					req.Request.Messages = append(req.Request.Messages, pair...)
				}
			} else {
				req.Request.Messages = append(req.Request.Messages, effortToolResult("toolu_done")...)
			}
			reply := routeOK(t, f, req)
			assertControls(t, reply, controls)
			r := autoRead(t, mem, req)
			p := r.Pend[req.AttemptID]
			if value(reply.Model) != tc.want || p.E != contract.StateEffort(tc.active) || !p.EffortBeta || bool(r.Rate.Due) != noDistinct {
				t.Fatalf("wrong replay/late advice: reply=%+v pending=%+v rate=%+v", reply, p, r.Rate)
			}
			if noDistinct && (r.Fail == nil || r.Fail.Seen == nil || r.Fail.Esc != nil || r.Vote.T != before.Vote.T) {
				t.Fatalf("collapsed pairs consumed escalation: fail=%+v vote=%+v", r.Fail, r.Vote)
			}
			if tc.repeat && !noDistinct && (r.Fail == nil || r.Fail.Esc == nil || r.Fail.Hold <= r.Vote.T || r.Vote.T != before.Vote.T+1) {
				t.Fatalf("failed to consume escalation: fail=%+v vote=%+v", r.Fail, r.Vote)
			}
			if tc.engine != contract.RolloutAuto {
				return
			}
			if tc.repeat && tc.want == "route-big" && (r.Auto.EP.Value != nil || value(p.A.Esc) != value(r.N)) {
				t.Fatalf("stronger replay did not stage the escalation sequence: %+v", r.Auto)
			}
			autoSuccess(t, f, reply, tc.want)
			after := autoRead(t, mem, req)
			if after.Pin.M != tc.want || after.Pin.E != contract.StateEffort(tc.active) {
				t.Fatalf("did not settle the replayed pair: %+v", after.Pin)
			}
			if tc.repeat {
				if value(after.Auto.Headroom) != (tc.want == "route-small") || after.Auto.EP.Value != nil {
					t.Fatalf("headroom must reflect whether a stronger pair served: %+v", after.Auto)
				}
				return
			}
			if p.A == nil || value(p.A.Demand) != 3 || p.A.Accept != nil || p.A.Change != nil ||
				value(after.Auto.Demand) != 3 || value(after.Auto.RoutedDemand) != value(before.Auto.RoutedDemand) {
				t.Fatalf("deferred effort acknowledged its proposal: pending=%+v auto=%+v", p.A, after.Auto)
			}

			// New user input can apply the high proposal that the tool loop deferred.
			rating := row.Given.Classifier.Rating
			rating.Tier, rating.P = contract.TierHigh, contract.TierProbabilities{High: 1}
			req.AttemptID = req.AttemptID[:len(req.AttemptID)-1] + "3"
			req.Request.Messages = append(req.Request.Messages, effortText("assistant", "Done."), effortText("user", "Explain why."))
			next := routeOK(t, f, req)
			assertControls(t, next, append(slices.Clone(controls), contract.EffortMessage{Before: 5, Effort: contract.EffortHigh}))
			autoSuccess(t, f, next, "route-big")
			if after = autoRead(t, mem, req); after.Pin.E != "high" || value(after.Auto.RoutedDemand) != 3 {
				t.Fatalf("next user turn did not settle the proposed pair and demand: %+v", after)
			}
		})
	}
}

func TestSameEffortAskRetryKeepsControlsWhenModelIsHeld(t *testing.T) {
	row := autoCase(t)
	cfg := &row.Given.Catalog.Value
	for group, id := range map[contract.CatalogName]contract.CatalogName{"route-small": "claude-haiku-5-5", "route-big": "claude-opus-5-5"} {
		m := cfg.Models[group]
		m.ID, m.Provider, m.Domain = id, "anthropic", new(contract.CatalogName("native"))
		m.Extra["cache"] = json.RawMessage(`{"effortScope":"shared"}`)
		m.Efforts["low"] = json.RawMessage(`{"/output_config/effort":"low","/thinking":{"type":"adaptive"}}`)
		if group == "route-big" {
			m.Extra["capability"] = json.RawMessage(`{"low":0,"high":3}`)
		}
		cfg.Models[group] = m
	}
	d, req, mem := autoSetup(t, row)
	f := New(d, Options{})
	req.AllowedModels, req.Request.EffortBetaModels = []string{"route-small"}, []string{"route-small", "route-big"}
	controls := []contract.EffortMessage{{Before: 1, Effort: contract.EffortLow}}
	first := routeOK(t, f, req)
	assertControls(t, first, controls)
	autoSuccess(t, f, first, "route-small")
	req.AttemptID = req.AttemptID[:len(req.AttemptID)-1] + "2"
	req.Request.Messages = append(req.Request.Messages, effortText("assistant", "Done."), effortText("user", "And the next task?"))
	assertControls(t, routeOK(t, f, req), controls)
	if r := autoRead(t, mem, req); r.EffortTurn != 3 || len(r.EffortChanges) != 1 {
		t.Fatalf("same-effort ask did not open a beta turn without a new control: %+v", r)
	}
	if err := mem.SetHold(t.Context(), state.ModelHoldKey(tenant, "route-small"), time.Minute); err != nil {
		t.Fatal(err)
	}
	req.AttemptID = req.AttemptID[:len(req.AttemptID)-1] + "3"
	req.AllowedModels = append(req.AllowedModels, "route-big")
	retry := routeOK(t, f, req)
	assertControls(t, retry, controls)
	if r := autoRead(t, mem, req); value(retry.Model) != "route-big" || r.Pend[req.AttemptID].E != "low" || len(r.EffortChanges) != 1 {
		t.Fatalf("held-model retry did not keep the staged effort: reply=%+v record=%+v", retry, r)
	}
}

func assertDeferredEffortCost(t *testing.T, in policy.Input) {
	t.Helper()
	m, _ := in.Catalog.Model("route-small")
	move := policy.Selection{Alias: "route-small", Model: m.GatewayModel, Effort: contract.EffortLow, Domain: m.Domain}
	obs := contract.CacheObservation{At: 1000, Reads: 250_000, Out: 5}
	cost := policy.CostInput{Catalog: in.Catalog, Move: move, Tokens: 300_000, MaxTokens: 32,
		Now: time.UnixMilli(1000), Observations: map[string]contract.CacheObservation{"anthropic/route-small//low": obs},
		ReplayEffort: func(s policy.Selection, _ bool) contract.Effort {
			return replayEffort(in, policy.Decision{Selected: &s})
		},
	}
	if got := policy.GatewayCost(cost).Move; got.Warm || !got.ColdWriteKnown || got.ColdWriteUSD <= 2 {
		t.Fatalf("deferred replay borrowed warm legacy evidence: %+v", got)
	}
	cost.Observations["anthropic/route-small//per-message"] = obs
	if got := policy.GatewayCost(cost).Move; !got.Warm || got.ColdWriteKnown {
		t.Fatalf("replay did not use its warm cache evidence: %+v", got)
	}
}

func effortToolResult(id string) []contract.Message {
	return []contract.Message{
		{Role: "assistant", Content: []contract.Block{{Type: contract.BlockToolUse, ID: &id, Name: new("Read"), Act: new(contract.ToolRead)}}},
		{Role: "user", Content: []contract.Block{{Type: contract.BlockToolResult, ToolUseID: &id, Text: new("OK"), IsError: new(false)}}},
	}
}

func observeEffortRead(t *testing.T, f *Flow, reply contract.RouteReply, output int64) {
	t.Helper()
	if err := f.Outcome(t.Context(), contract.Outcome{
		Kind: contract.OutcomeSuccess, Receipt: reply.Receipt,
		Served: &contract.Served{ModelGroup: "route-small", ModelID: "fixture-deployment"},
		Usage:  &contract.Usage{Input: 5, CacheRead: 40, Output: output},
	}); err != nil {
		t.Fatal(err)
	}
}

func assertControls(t *testing.T, reply contract.RouteReply, want []contract.EffortMessage) {
	t.Helper()
	if !slices.Equal(reply.EffortMessages, want) {
		t.Fatalf("model %v, reason %v, controls %+v; want %+v", value(reply.Model), reply.Reason, reply.EffortMessages, want)
	}
	for _, patch := range reply.Patch {
		if patch.Path == contract.PathOutputConfigEffort {
			t.Fatalf("per-message effort also patched top-level effort: %+v", patch)
		}
	}
}

func effortText(role, text string) contract.Message {
	return contract.Message{Role: role, Content: []contract.Block{{Type: contract.BlockText, Text: &text}}}
}
