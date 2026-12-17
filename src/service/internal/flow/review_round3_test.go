package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
)

func appendToolLoop(t *testing.T, req *contract.RouteRequest) *string {
	t.Helper()
	blocks := loadCase(t, "continuation").Expect.Projection.Request.Messages
	assistant := blocks[1]
	assistant.Content = append([]contract.Block{req.Request.Messages[1].Content[0]}, assistant.Content...)
	req.Request.Messages = append(req.Request.Messages, assistant, blocks[2])
	view, err := protocol.View(req.Request)
	if err != nil {
		t.Fatal(err)
	}
	return new(protocol.Fingerprint(view.Messages[len(view.Messages)-2]))
}

func TestSettledDomainBoundaryPreservesThinking(t *testing.T) {
	for _, withFingerprint := range []bool{false, true} {
		name := "move without fingerprint"
		if withFingerprint {
			name = "one provider with two domains"
		}
		t.Run(name, func(t *testing.T) {
			d, req, mem := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			row.Given.Catalog.Value.AliasDefaults["router/pin-low"] = "route-small"
			if withFingerprint {
				m := row.Given.Catalog.Value.Models["route-other"]
				m.Provider = "mock-a"
				row.Given.Catalog.Value.Models["route-other"] = m
			} else {
				rec, _, err := mem.Read(t.Context(), scopeOf(req))
				if err != nil {
					t.Fatal(err)
				}
				rec.Prov = nil
				mem.Put(scopeOf(req), rec, time.Hour)
			}
			d.Catalogs = fixtureCatalog(t, row)
			req.RequestedModel = "router/pin-low"
			req.AllowedModels = append(req.AllowedModels, req.RequestedModel)
			f := New(d, Options{})
			first, err := f.Route(t.Context(), req)
			if err != nil || value(first.Model) != "route-other" {
				t.Fatalf("opening route=%s: %v", value(first.Model), err)
			}
			fp := appendToolLoop(t, &req)
			if !withFingerprint {
				fp = nil
			}
			err = f.Outcome(t.Context(), contract.Outcome{Receipt: first.Receipt, Kind: contract.OutcomeSuccess, Served: &contract.Served{ModelGroup: "route-other", ModelID: "opaque-deployment", APIBase: "http://127.0.0.1"}, OutputFingerprint: fp})
			if err != nil {
				t.Fatal(err)
			}
			var history []byte
			for _, id := range []string{"018bcfe5-6800-7000-8000-000000000022", "018bcfe5-6800-7000-8000-000000000023"} {
				req.AttemptID = id
				reply, err := f.Route(t.Context(), req)
				if err != nil || value(reply.Model) != "route-other" || len(reply.History) != 1 || reply.History[0].Op != contract.HistoryStripThinking || !slices.Equal(reply.History[0].Ordinals, []uint64{1}) {
					t.Fatalf("continuation model=%s, history=%+v: %v", value(reply.Model), reply.History, err)
				}
				raw, err := json.Marshal(reply.History)
				if err != nil {
					t.Fatal(err)
				}
				if history != nil && !bytes.Equal(history, raw) {
					t.Fatalf("history changed: %s to %s", history, raw)
				}
				history = raw
			}
		})
	}
}

func TestStatelessAskAndContinuationStayInAliasDomain(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		sameDomain, allowMove bool
		ownAlias              contract.CatalogName
		ownFallback           bool
	}{
		{name: "foreign domain"},
		{name: "shared domain across providers", sameDomain: true, allowMove: true},
		{name: "source requires own history", sameDomain: true, ownAlias: "route-small"},
		{name: "destination requires own history", sameDomain: true, ownAlias: "route-other"},
		{name: "alias fallback requires own history", sameDomain: true, ownFallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, _ := setup(t, "cross-provider-new-ask")
			row := loadCase(t, "cross-provider-new-ask")
			cfg := row.Given.Catalog.Value
			if tc.sameDomain {
				m := cfg.Models["route-other"]
				m.Domain = new(contract.CatalogName("mock-a"))
				cfg.Models["route-other"] = m
			}
			if tc.ownAlias != "" {
				m := cfg.Models[tc.ownAlias]
				m.Extra["requiresOwnHistory"] = json.RawMessage(`true`)
				cfg.Models[tc.ownAlias] = m
			}
			if tc.ownFallback {
				m := cfg.Models["route-small"]
				m.GatewayModel = "route-standin"
				m.Extra = map[string]json.RawMessage{"requiresOwnHistory": json.RawMessage(`true`), "contextWindow": m.Extra["contextWindow"]}
				cfg.Models["route-standin"] = m
				cfg.CandidateOrder = append(cfg.CandidateOrder, "route-standin")
				cfg.Extra["fallbacks"] = json.RawMessage(`{"route-small":["route-standin"]}`)
			}
			if tc.ownAlias != "" || tc.ownFallback {
				for alias, model := range cfg.Models {
					model.Provider = "mock-a"
					cfg.Models[alias] = model
				}
			}
			row.Given.Catalog.Value = cfg
			d.Catalogs = fixtureCatalog(t, row)
			req.Identity.Session = nil
			d.Cost = func(policy.CostInput) policy.CostEstimate {
				return policy.CostEstimate{Known: true, Stay: policy.Arm{Known: true, HorizonUSD: 1}, Move: policy.Arm{Known: true, HorizonUSD: .01}}
			}
			d.Raters = raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
				return *row.Given.Classifier.Rating, nil
			})
			f := New(d, Options{})
			first, err := f.Route(t.Context(), req)
			if err != nil || (value(first.Model) == "route-other") != tc.allowMove || len(first.History) != 0 {
				t.Errorf("ask model=%s history=%+v: %v", value(first.Model), first.History, err)
			}
			appendToolLoop(t, &req)
			req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
			next, err := f.Route(t.Context(), req)
			if err != nil || next.Model != nil || next.Reason != contract.ReasonNoScope || len(next.History) != 0 || len(next.Patch) != 0 {
				t.Fatalf("stateless continuation %+v: %v", next, err)
			}
		})
	}
}
