package flow

import (
	"encoding/json"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestFallbackTierByEngine(t *testing.T) {
	for _, tc := range []struct {
		engine contract.RolloutEngine
		tier   contract.Tier
	}{{contract.RolloutTable, contract.TierHigh}, {contract.RolloutAuto, ""}} {
		t.Run(string(tc.engine), func(t *testing.T) {
			row := autoCase(t)
			cfg := &row.Given.Catalog.Value
			cfg.Rollout.Engine = tc.engine
			cfg.RoutingEngine = nil
			cfg.Models["route-big"].Efforts["low"] = cfg.Models["route-small"].Efforts["low"]
			cfg.Routes[contract.TierHigh] = contract.CatalogRoute{Model: "route-big", Effort: "low"}
			cfg.Extra["fallbacks"] = json.RawMessage(`{"route-small":["route-big"]}`)
			d, req, mem := autoSetup(t, row)
			f := New(d, Options{})
			reply := routeOK(t, f, req)
			if value(reply.Model) != "route-small" || len(reply.Fallbacks) != 1 || reply.Fallbacks[0].Model != "route-big" {
				t.Fatalf("expected the same route and fallback for both engines: %+v", reply)
			}
			pending := autoRead(t, mem, req).Pend[req.AttemptID]
			if fb := pending.FB; fb == nil || fb.M != "route-big" || fb.E != pending.E || value(fb.Tier) != tc.tier || (fb.Tier == nil) != (tc.tier == "") {
				t.Fatalf("staged fallback %+v, want tier %q and effort %q", fb, tc.tier, pending.E)
			}
			autoSuccess(t, f, reply, "route-big")
			if pin := autoRead(t, mem, req).Pin; pin == nil || pin.M != "route-big" || pin.E != pending.E || value(pin.Tier) != tc.tier || (pin.Tier == nil) != (tc.tier == "") {
				t.Errorf("settled fallback pin %+v, want tier %q and effort %q", pin, tc.tier, pending.E)
			}
		})
	}
}
