package flow

import (
	"slices"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestContinuationFollowsUnsettledDomain(t *testing.T) {
	d, req, mem := setup(t, "cross-provider-new-ask")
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
	appendToolLoop(t, &req)
	req.AttemptID = "018bcfe5-6800-7000-8000-000000000022"
	next, err := f.Route(t.Context(), req)
	if err != nil || next.Reason != contract.ReasonPinned || value(next.Model) != "route-other" || len(next.History) != 1 || next.History[0].Op != contract.HistoryStripThinking || !slices.Equal(next.History[0].Ordinals, []uint64{1}) {
		t.Errorf("continued model=%s reason=%s history=%+v: %v", value(next.Model), next.Reason, next.History, err)
	}
	rec, _, err := mem.Read(t.Context(), scopeOf(req))
	if err != nil || rec.Pin == nil || rec.Pin.D != "mock-a" || rec.Pend[req.AttemptID].D != "mock-b" {
		t.Fatalf("pending route must follow B without settling pin A: %+v, %v", rec, err)
	}
}

func TestOutcomeRetainsDecisionTimeDomain(t *testing.T) {
	for _, tc := range []struct{ name, group, domain string }{
		{"primary", "route-small", "mock-a"},
		{"fallback", "standin-group", "mock-a"},
		{"other group", "route-other", "mock-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, req, mem := setup(t, "new-ask")
			row := loadCase(t, "hold-ordered")
			cfg := row.Given.Catalog.Value
			cfg.AliasDefaults["router/pin-low"] = "route-small"
			d.Catalogs = fixtureCatalog(t, row)
			req.RequestedModel = "router/pin-low"
			req.AllowedModels = append(req.AllowedModels, req.RequestedModel, "standin-group")
			first, err := New(d, Options{}).Route(t.Context(), req)
			if err != nil || value(first.Model) != "route-small" || len(first.Fallbacks) != 1 || first.Fallbacks[0].Model != "standin-group" {
				t.Fatalf("route=%+v: %v", first, err)
			}
			for _, a := range []contract.CatalogName{"route-small", "route-standin"} {
				m := cfg.Models[a]
				m.Domain = new(contract.CatalogName("moved-catalog-domain"))
				cfg.Models[a] = m
			}
			d.Catalogs = fixtureCatalog(t, row)
			e := contract.Outcome{Receipt: first.Receipt, Kind: contract.OutcomeSuccess, Served: &contract.Served{ModelGroup: tc.group, ModelID: "opaque-deployment", APIBase: "http://127.0.0.1"}, OutputFingerprint: new("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")}
			if err = New(d, Options{}).Outcome(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			rec, _, err := mem.Read(t.Context(), scopeOf(req))
			if err != nil || rec.Pin == nil || rec.Pin.D != tc.domain || len(rec.Prov) != 1 || rec.Prov[0].Domain != tc.domain {
				t.Fatalf("pin=%+v provenance=%+v: %v; want domain %s", rec.Pin, rec.Prov, err, tc.domain)
			}
		})
	}
}
