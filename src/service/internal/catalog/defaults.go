package catalog

import (
	"math"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

type PolicyConfig struct {
	AdaptiveEconomics                                                        bool             `json:",omitempty"`
	EffortCeiling                                                            *contract.Effort `json:",omitempty"`
	UpgradeVotes, DowngradeVotes, DowngradeHorizonTurns, EscalationHoldTurns int
	ReviewEveryRequests, MinDwellRequests, OutputEstimateTokens              int
	UpgradeBase, UpgradeSlope, UpgradePivotUSD, JumpConfidence               float64
	DowngradeMass, DowngradeSlope, DowngradePivotUSD, ContinuationMass       float64
	CashCapUSD, ActivityMass, InLoopMoveBar                                  float64
}

type StateConfig struct{ ScopeTTL, PendingTTL time.Duration }
type TurnConfig struct{ HarnessPrefixes []string }
type CacheConfig struct {
	Mode, EffortScope      string
	WriteMultiplier, TTLMS map[string]float64
	WarmMarginMS           float64
}

// Defaults are per parse: none of these maps or slices are shared between tenants.
func defaults() *Catalog {
	mode, activity := contract.ModeBalanced, contract.ActivityRoutingOn // §8 legacy defaults; old configuration.md:475–479
	return &Catalog{
		core: contract.Catalog{
			Mode: &mode, ActivityRouting: &activity, BaselineTier: contract.TierLow, // §8 legacy defaults
			Rollout: &contract.Rollout{State: contract.RolloutLive, Engine: contract.RolloutTable}, // §8 new keys
		},
		policy: PolicyConfig{ // §8 policy defaults and inLoopMoveBar
			UpgradeVotes: 2, UpgradeBase: .75, UpgradeSlope: .15, UpgradePivotUSD: .5, JumpConfidence: .95,
			DowngradeVotes: 2, DowngradeMass: .9, DowngradeSlope: .08, DowngradePivotUSD: .5, DowngradeHorizonTurns: 5,
			ContinuationMass: .7, EscalationHoldTurns: 2, CashCapUSD: 2, ActivityMass: .6, ReviewEveryRequests: 4, MinDwellRequests: 8,
			InLoopMoveBar: .85, OutputEstimateTokens: 1024,
		},
		state:      StateConfig{4 * time.Hour, 10 * time.Minute},                                                                                                          // §8 state.*
		holds:      map[string]time.Duration{"rate_limit": 5 * time.Minute, "overload": 5 * time.Minute, "server": 2 * time.Minute, "not_found": time.Hour},               // §8 holds
		turn:       TurnConfig{[]string{"<system-reminder>", "<command-name>", "<local-command-stdout>", "This session is being continued from a previous conversation"}}, // §8 turn.harnessPrefixes; §6; contract fixture
		classifier: ClassifierConfig{DeadlineMS: 300, RecentTurns: 6, MaxTextChars: 1200, Clients: defaultClients()},                                                      // §8; active and effective timeout unset
		cache:      defaultCache(),
	}
}

func defaultCache() CacheConfig {
	return CacheConfig{EffortScope: "unknown", WriteMultiplier: map[string]float64{"5m": 1.25, "1h": 2}, TTLMS: map[string]float64{"5m": 300000, "1h": 3600000}, WarmMarginMS: 30000}
}

func parsePolicy(o object, p PolicyConfig, base bool) PolicyConfig {
	if base {
		field(o, "adaptiveEconomics", false, &p.AdaptiveEconomics, boolean)
		field(o, "effortCeiling", false, &p.EffortCeiling, optional(enumValue(contract.Effort.IsValid)))
	}
	for key, dst := range map[string]*int{"upgradeVotes": &p.UpgradeVotes, "downgradeVotes": &p.DowngradeVotes, "downgradeHorizonTurns": &p.DowngradeHorizonTurns, "escalationHoldTurns": &p.EscalationHoldTurns, "outputEstimateTokens": &p.OutputEstimateTokens} {
		field(o, key, false, dst, intRange(1, math.MaxInt))
	}
	for key, dst := range map[string]*int{"reviewEveryRequests": &p.ReviewEveryRequests, "minDwellRequests": &p.MinDwellRequests} {
		field(o, key, false, dst, intRange(0, math.MaxInt))
	}
	for key, dst := range map[string]*float64{"upgradeBase": &p.UpgradeBase, "jumpConfidence": &p.JumpConfidence, "downgradeMass": &p.DowngradeMass, "continuationMass": &p.ContinuationMass, "activityMass": &p.ActivityMass, "inLoopMoveBar": &p.InLoopMoveBar} {
		field(o, key, false, dst, probability)
	}
	for key, dst := range map[string]*float64{"upgradeSlope": &p.UpgradeSlope, "downgradeSlope": &p.DowngradeSlope, "cashCapUsd": &p.CashCapUSD} {
		field(o, key, false, dst, nonnegative)
	}
	field(o, "upgradePivotUsd", false, &p.UpgradePivotUSD, positive)
	field(o, "downgradePivotUsd", false, &p.DowngradePivotUSD, positive)
	o.finish()
	return p
}

func duration(d *decoder, path string, v any) time.Duration {
	if s, ok := v.(string); ok {
		if t, err := time.ParseDuration(s); err == nil && t > 0 {
			return t
		}
	}
	d.fault(path, "expected positive duration")
	return 0
}

func parseCache(o object, c CacheConfig) CacheConfig {
	field(o, "mode", false, &c.Mode, enumValue(func(s string) bool { return s == "explicit" || s == "automatic" || s == "disabled" }))
	field(o, "effortScope", false, &c.EffortScope, enumValue(func(s string) bool { return s == "auto" || s == "shared" || s == "separate" || s == "unknown" }))
	field(o, "warmMarginMs", false, &c.WarmMarginMS, nonnegative)
	for key, m := range map[string]map[string]float64{"writeMultiplier": c.WriteMultiplier, "ttlMs": c.TTLMS} {
		o.child(key, false, func(path string, v any) {
			for k, x := range o.d.object(path, v).fields {
				p := at(path, k)
				identifier[string](o.d, p, k)
				m[k] = positive(o.d, p, x)
			}
		})
	}
	o.finish()
	return c
}
