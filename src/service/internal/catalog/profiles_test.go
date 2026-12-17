package catalog_test

import (
	"path/filepath"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestWorkSSOFirst(t *testing.T) {
	c := parse(t, read(t, "../../../../deploy/personal/work.example.json"))
	var groups []string
	for _, name := range c.CandidateOrder() {
		m, _ := c.Model(name)
		groups = append(groups, string(m.GatewayModel))
		for _, hop := range c.Fallbacks(name) {
			fallback, _ := c.Model(hop.Model)
			if m.TierCapability != fallback.TierCapability {
				t.Errorf("%s and %s have different unrated capabilities: %g vs %g", name, hop.Model, m.TierCapability, fallback.TierCapability)
			}
		}
	}
	// Above Haiku's price threshold GLM Flash wins. At zero demand the
	// cheaper capability rank breaks a price tie before candidate order.
	d, err := policy.ChooseRoute(policy.Input{
		Catalog: c, Turn: turn.NewAsk, RequestedModel: "router/auto", AllowedModels: groups,
		InputTokens: new(120000), View: protocol.TurnView{MaxTokens: 1024, Messages: []protocol.Message{
			{Role: "user", Parts: []protocol.Part{{Kind: protocol.KindText, Text: "nothink short answer"}}},
		}},
	})
	if err != nil || d.Selected == nil || d.Selected.Alias != "valar-glm-flash-sso" || d.Fallback == nil || d.Fallback.Alias != "valar-glm-flash-key" {
		t.Fatalf("expected GLM Flash SSO then key, got %+v then %+v, err=%v", d.Selected, d.Fallback, err)
	}
}

func TestExampleCapabilitiesDoNotDecrease(t *testing.T) {
	files, err := filepath.Glob("../../../../deploy/personal/*.example.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("example catalogs: %v, %v", files, err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			c := parse(t, read(t, file))
			for _, name := range c.CandidateOrder() {
				m, _ := c.Model(name)
				last := map[string]float64{}
				for _, effort := range []contract.Effort{contract.EffortNone, contract.EffortLow, contract.EffortMedium, contract.EffortHigh, contract.EffortXHigh, contract.EffortMax} {
					rating, ok := m.Capability[effort]
					if !ok {
						continue
					}
					values := map[string]float64{}
					if rating.Default != nil {
						for _, activity := range []string{"default", "code", "debug", "explore", "plan", "review", "ops", "docs"} {
							values[activity] = *rating.Default
						}
					}
					for activity, value := range rating.Activities {
						values[string(activity)] = value
					}
					for activity, value := range values {
						if previous, found := last[activity]; found && value < previous {
							t.Errorf("%s %s %s: %g < %g", name, effort, activity, value, previous)
						}
						last[activity] = value
					}
				}
			}
		})
	}
}

func TestProfileCatalogs(t *testing.T) {
	for _, profile := range []string{"work", "personal"} {
		t.Run(profile, func(t *testing.T) {
			c := parse(t, read(t, filepath.Join("../../../../deploy/personal", profile+".example.json")))
			if rollout := c.Rollout(); rollout.State != contract.RolloutLive || rollout.Engine != contract.RolloutAuto || c.ActivityRouting() != contract.ActivityRoutingOn {
				t.Fatal("expected live Auto with activity routing")
			}
			for alias, want := range map[string]contract.Mode{
				"router/auto":          contract.ModeBalanced,
				"router/auto-cost":     contract.ModeCost,
				"router/auto-balanced": contract.ModeBalanced,
				"router/auto-quality":  contract.ModeQuality,
			} {
				if _, ok := c.AliasDefault(alias); !ok || c.ModeForRequest(alias, "") != want {
					t.Errorf("missing %s or wrong mode, want %s", alias, want)
				}
				for _, name := range c.CandidateOrder() {
					m, ok := c.Model(name)
					if !ok || m.AutoUse[want] != "" || m.RequiresOwnHistory || m.ContextWindow == nil || *m.ContextWindow == 0 || len(m.Efforts) == 0 {
						t.Errorf("%s excludes %s from normal selection", alias, name)
					}
				}
			}
		})
	}
}
