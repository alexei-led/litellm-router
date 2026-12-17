package catalog

import (
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func (d *decoder) load(c *Catalog, o object) {
	if o.fields == nil {
		return
	}
	d.loadModels(c, o)
	d.loadRoutes(c, o)
	c.rankRouteModels()
	d.loadRollout(c, o)
	field(o, "baselineTier", false, &c.core.BaselineTier, enumValue(contract.Tier.IsRated))
	field(o, "mode", false, c.core.Mode, enumValue(contract.Mode.IsValid))
	field(o, "activityRouting", false, c.core.ActivityRouting, enumValue(contract.ActivityRouting.IsValid))
	o.child("margin", false, func(path string, v any) {
		c.core.Margin = make(map[contract.Mode]contract.Probability)
		for k, x := range d.object(path, v).fields {
			p := at(path, k)
			mode := enumValue(contract.Mode.IsValid)(d, p, k)
			c.core.Margin[mode] = contract.Probability(probability(d, p, x))
		}
	})
	o.child("activityHorizonRequests", false, func(path string, v any) {
		c.core.ActivityHorizonRequests = make(map[contract.Activity]uint64)
		for k, x := range d.object(path, v).fields {
			p := at(path, k)
			a := enumValue(contract.Activity.IsColumn)(d, p, k)
			n := intRange(1, math.MaxInt)(d, p, x)
			if n > 0 {
				c.core.ActivityHorizonRequests[a] = uint64(n)
			}
		}
	})
	o.child("policy", false, func(path string, v any) { c.policy = parsePolicy(d.object(path, v), c.policy, true) })
	// Only Table applies the legacy per-mode policy presets (contract §7.3).
	c.modes = map[contract.Mode]PolicyConfig{
		contract.ModeCost:    modePolicy(c.policy, 2, .75, .98, 1, .65, 4, 1), // old lib/config.mjs:177–187
		contract.ModeQuality: modePolicy(c.policy, 1, .6, .9, 3, .95, 16, 4),  // old lib/config.mjs:189–198
	}
	o.child("modes", false, func(path string, v any) {
		for k, x := range d.object(path, v).fields {
			p := at(path, k)
			mode := enumValue(func(m contract.Mode) bool { return m == contract.ModeCost || m == contract.ModeQuality })(d, p, k)
			entry := d.object(p, x)
			entry.child("policy", false, func(path string, v any) { c.modes[mode] = parsePolicy(d.object(path, v), c.modes[mode], false) })
			entry.finish()
		}
	})
	o.child("state", false, func(path string, v any) {
		x := d.object(path, v)
		field(x, "scopeTtl", false, &c.state.ScopeTTL, duration)
		field(x, "pendingTtl", false, &c.state.PendingTTL, duration)
		x.finish()
	})
	o.child("turn", false, func(path string, v any) {
		x := d.object(path, v)
		x.child("harnessPrefixes", false, func(path string, v any) {
			c.turn.HarnessPrefixes = nil
			d.list(path, v, func(p string, v any) {
				prefix := stringValue[string](d, p, v)
				if prefix == "" {
					d.fault(p, "expected nonempty prefix")
				}
				c.turn.HarnessPrefixes = append(c.turn.HarnessPrefixes, prefix)
			})
		})
		x.finish()
	})
	o.child("holds", false, func(path string, v any) {
		x := d.object(path, v)
		for k, t := range c.holds {
			field(x, k, false, &t, duration)
			c.holds[k] = t
		}
		x.finish()
	})
	o.child("cache", false, func(path string, v any) { c.cache = parseCache(d.object(path, v), c.cache) })
	o.child("fallbacks", false, func(path string, v any) { d.loadFallbacks(c, d.object(path, v)) })
	defaultClassifier := c.classifier
	o.child("context", false, func(path string, v any) {
		x := d.object(path, v)
		field(x, "recentTurns", false, &c.classifier.RecentTurns, intRange(0, 6))
		field(x, "maxTextChars", false, &c.classifier.MaxTextChars, intRange(1, 1200))
		x.finish()
	})
	o.child("classifier", false, func(path string, v any) {
		if _, ok := v.(string); ok {
			c.classifier = defaultClassifier
			c.Ignored = append(c.Ignored, path)
			return
		}
		c.classifier = parseClassifier(d.object(path, v), c.classifier)
	})
	for _, key := range []string{"classifiers", "subagentRouting", "subagents"} {
		o.child(key, false, func(path string, v any) {
			c.Ignored = append(c.Ignored, path)
			if key == "subagentRouting" {
				enumValue(func(s string) bool { return s == "on" || s == "off" || s == "shadow" })(d, path, v)
			}
			if key == "subagents" {
				x := d.object(path, v)
				for _, k := range []string{"light", "standard", "heavy"} {
					x.child(k, false, func(p string, v any) { identifier[string](d, p, v) })
				}
				x.child("heavyMass", false, func(p string, v any) { probability(d, p, v) })
				x.child("types", false, func(p string, v any) {
					for k, t := range d.object(p, v).fields {
						if t != nil {
							identifier[string](d, at(p, k), t)
						}
					}
				})
				x.finish()
			}
		})
	}
	o.finish()
}

func modePolicy(p PolicyConfig, up int, base, jump float64, down int, mass float64, dwell, hold int) PolicyConfig {
	p.UpgradeVotes, p.UpgradeBase, p.JumpConfidence = up, base, jump
	p.DowngradeVotes, p.DowngradeMass, p.MinDwellRequests, p.EscalationHoldTurns = down, mass, dwell, hold
	return p
}

func (d *decoder) loadRollout(c *Catalog, o object) {
	var legacy contract.RoutingEngine
	field(o, "routingEngine", false, &legacy, enumValue(contract.RoutingEngine.IsValid))
	mapped := contract.RolloutTable
	if legacy == contract.RoutingAuto {
		mapped = contract.RolloutAuto
	}
	if _, ok := o.fields["rollout"]; !ok {
		c.core.Rollout.Engine = mapped
		if legacy == contract.RoutingShadow {
			c.core.Rollout.State = contract.RolloutShadow
		}
		return
	}
	o.child("rollout", false, func(path string, v any) {
		x := d.object(path, v)
		field(x, "state", false, &c.core.Rollout.State, enumValue(contract.RolloutState.IsValid))
		field(x, "engine", false, &c.core.Rollout.Engine, enumValue(contract.RolloutEngine.IsValid))
		if legacy != "" && c.core.Rollout.Engine != "" && mapped != c.core.Rollout.Engine {
			d.fault(at(o.path, "routingEngine"), "conflicts with rollout.engine")
		}
		x.finish()
	})
}

func (d *decoder) loadModels(c *Catalog, o object) {
	o.child("models", true, func(path string, v any) {
		x := d.object(path, v)
		if x.fields != nil && len(x.fields) == 0 {
			d.fault(path, "expected at least one model")
		}
		c.models = make(map[contract.CatalogName]Model, len(x.fields))
		c.groupAliases = make(map[contract.CatalogName]contract.CatalogName, len(x.fields))
		for _, key := range slices.Sorted(maps.Keys(x.fields)) {
			p := at(path, key)
			alias := identifier[contract.CatalogName](d, p, key)
			m := parseModel(d.object(p, x.fields[key]))
			if m.GatewayModel != "" {
				if _, exists := c.groupAliases[m.GatewayModel]; exists {
					d.fault(at(p, "gateway_model"), "gateway_model already assigned to another model alias")
				}
				c.groupAliases[m.GatewayModel] = alias
			}
			c.models[alias] = m
		}
		providers := make(map[contract.CatalogName]bool)
		for _, m := range c.models {
			providers[m.Provider] = true
		}
		if len(providers) > 1 {
			for alias, m := range c.models {
				if m.RequiresOwnHistory {
					d.fault(at(at(path, string(alias)), "requiresOwnHistory"), "requires a single-provider catalog")
				}
			}
		}
	})
	o.child("aliasDefaults", true, func(path string, v any) {
		x := d.object(path, v)
		if x.fields != nil && len(x.fields) == 0 {
			d.fault(path, "expected at least one router alias")
		}
		c.core.AliasDefaults = make(map[string]contract.CatalogName, len(x.fields))
		for alias, value := range x.fields {
			p := at(path, alias)
			if strings.ContainsRune(alias, '\uFEFF') {
				d.fault(p, "expected nonempty identifier without whitespace")
			} else {
				identifier[string](d, p, alias)
			}
			if _, exists := c.AliasForGroup(contract.CatalogName(alias)); exists {
				d.fault(p, "routed alias conflicts with a declared gateway_model")
			}
			group := identifier[contract.CatalogName](d, p, value)
			if _, exists := c.AliasForGroup(group); group != "" && !exists {
				d.fault(p, "not a declared gateway_model")
			}
			c.core.AliasDefaults[alias] = group
		}
	})
	o.child("candidateOrder", true, func(path string, v any) {
		seen := make(map[contract.CatalogName]bool)
		d.list(path, v, func(p string, v any) {
			a := identifier[contract.CatalogName](d, p, v)
			if a == "" {
				return
			}
			if _, ok := c.models[a]; !ok {
				d.fault(p, "not a model alias")
			}
			if seen[a] {
				d.fault(p, "model alias listed twice")
			}
			seen[a] = true
			c.core.CandidateOrder = append(c.core.CandidateOrder, a)
		})
		for a := range c.models {
			if !seen[a] {
				d.fault(path, "must list each model exactly once")
				break
			}
		}
	})
}

func mergeRoute(r contract.CatalogRoute, override contract.CatalogActivityRoute) contract.CatalogRoute {
	if override.Model != nil {
		r.Model = *override.Model
	}
	if override.Effort != nil {
		r.Effort = *override.Effort
	}
	return r
}

func (d *decoder) loadRoutes(c *Catalog, o object) {
	o.child("routes", true, func(path string, v any) {
		x := d.object(path, v)
		c.core.Routes = make(contract.CatalogRouteTable, len(x.fields))
		for _, tier := range []contract.Tier{contract.TierMicro, contract.TierLow, contract.TierMedium, contract.TierHigh} {
			x.child(string(tier), true, func(path string, v any) {
				cell := d.object(path, v)
				var r contract.CatalogRoute
				field(cell, "model", true, &r.Model, identifier[contract.CatalogName])
				field(cell, "effort", true, &r.Effort, enumValue(contract.Effort.IsValid))
				cell.finish()
				d.checkRoute(c, path, "effort", r)
				c.core.Routes[tier] = r
			})
		}
		x.finish()
	})
	o.child("activities", false, func(path string, v any) {
		c.core.Activities = make(map[contract.Activity]contract.CatalogActivityRouteTable)
		for k, x := range d.object(path, v).fields {
			p := at(path, k)
			activity := enumValue(contract.Activity.IsColumn)(d, p, k)
			routes := make(contract.CatalogActivityRouteTable)
			for key, value := range d.object(p, x).fields {
				p := at(p, key)
				tier := enumValue(contract.Tier.IsRated)(d, p, key)
				cell := d.object(p, value)
				var r contract.CatalogActivityRoute
				if cell.fields != nil && len(cell.fields) == 0 {
					d.fault(p, "expected model or effort override")
				}
				field(cell, "model", false, &r.Model, optional(identifier[contract.CatalogName]))
				field(cell, "effort", false, &r.Effort, optional(enumValue(contract.Effort.IsValid)))
				cell.finish()
				effortKey := "effort"
				if r.Model != nil && r.Effort == nil {
					effortKey = "model"
				}
				d.checkRoute(c, p, effortKey, mergeRoute(c.core.Routes[tier], r))
				routes[tier] = r
			}
			c.core.Activities[activity] = routes
		}
	})
}

func (c *Catalog) rankRouteModels() {
	// Visit the highest tier first so the lowest tier that names a model wins.
	for i, tier := range [...]contract.Tier{contract.TierHigh, contract.TierMedium, contract.TierLow, contract.TierMicro} {
		set := func(r contract.CatalogRoute) {
			if m, ok := c.models[r.Model]; ok {
				m.TierCapability = float64(3 - i)
				c.models[r.Model] = m
			}
		}
		set(c.core.Routes[tier])
		for _, column := range c.core.Activities {
			set(mergeRoute(c.core.Routes[tier], column[tier]))
		}
	}
}

func (d *decoder) checkRoute(c *Catalog, path, effortKey string, r contract.CatalogRoute) {
	if r.Model == "" {
		return
	}
	if m, ok := c.models[r.Model]; !ok {
		d.fault(at(path, "model"), "not a model alias")
	} else if _, ok := m.Efforts[r.Effort]; r.Effort != "" && !ok {
		d.fault(at(path, effortKey), "effort is not configured for the selected model")
	}
}
