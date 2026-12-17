// Package catalog loads checked tenant configuration without I/O.
package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

// Catalog holds immutable routing data. Ignored is diagnostic metadata, detached
// from the holder on Get. Accessors return copies of any mutable values.
type Catalog struct {
	Ignored      []string
	version      string
	core         contract.Catalog
	models       map[contract.CatalogName]Model
	groupAliases map[contract.CatalogName]contract.CatalogName
	policy       PolicyConfig
	modes        map[contract.Mode]PolicyConfig
	state        StateConfig
	turn         TurnConfig
	holds        map[string]time.Duration
	classifier   ClassifierConfig
	fallbacks    map[contract.CatalogName][]Fallback
	cache        CacheConfig
}

func (c *Catalog) Version() string           { return c.version }
func (c *Catalog) Rollout() contract.Rollout { return *c.core.Rollout }
func (c *Catalog) Mode() contract.Mode       { return *c.core.Mode }

// ModeForRequest applies the requested alias override, then an explicit mode, then the catalog default.
func (c *Catalog) ModeForRequest(requested string, mode contract.Mode) contract.Mode {
	switch requested[strings.LastIndexByte(requested, '/')+1:] {
	case "auto-cost":
		return contract.ModeCost
	case "auto-balanced":
		return contract.ModeBalanced
	case "auto-quality":
		return contract.ModeQuality
	}
	if mode.IsValid() {
		return mode
	}
	return c.Mode()
}

func (c *Catalog) ActivityRouting() contract.ActivityRouting { return *c.core.ActivityRouting }
func (c *Catalog) BaselineTier() contract.Tier               { return c.core.BaselineTier }
func (c *Catalog) AliasDefault(alias string) (contract.CatalogName, bool) {
	v, ok := c.core.AliasDefaults[alias]
	return v, ok
}

// AliasForGroup returns the catalog model alias for a LiteLLM gateway group.
func (c *Catalog) AliasForGroup(group contract.CatalogName) (contract.CatalogName, bool) {
	alias, ok := c.groupAliases[group]
	return alias, ok
}

func (c *Catalog) CandidateOrder() []contract.CatalogName { return slices.Clone(c.core.CandidateOrder) }
func (c *Catalog) Model(alias contract.CatalogName) (Model, bool) {
	v, ok := c.models[alias]
	return v.clone(), ok
}

// ModelIdentity returns immutable routing identifiers without copying model data.
func (c *Catalog) ModelIdentity(alias contract.CatalogName) (gateway, domain contract.CatalogName, ok bool) {
	v, ok := c.models[alias]
	return v.GatewayModel, v.Domain, ok
}

// ModelProvider returns the provider of an alias without copying model data.
func (c *Catalog) ModelProvider(alias contract.CatalogName) (contract.CatalogName, bool) {
	v, ok := c.models[alias]
	return v.Provider, ok
}

func (c *Catalog) Routes() contract.CatalogRouteTable { return maps.Clone(c.core.Routes) }

// Route overlays a column on the base tier. Pass an empty activity to use the
// base route when activity routing is off or no column was accepted.
func (c *Catalog) Route(tier contract.Tier, activity contract.Activity) (contract.CatalogRoute, bool) {
	r, ok := c.core.Routes[tier]
	return mergeRoute(r, c.core.Activities[activity][tier]), ok
}
func (c *Catalog) Margin(mode contract.Mode) contract.Probability { return c.core.Margin[mode] }
func (c *Catalog) ActivityHorizonRequests(activity contract.Activity) uint64 {
	return c.core.ActivityHorizonRequests[activity]
}
func (c *Catalog) Policy() PolicyConfig {
	p := c.policy
	p.EffortCeiling = copyPtr(p.EffortCeiling)
	return p
}
func (c *Catalog) TablePolicy(mode contract.Mode) PolicyConfig {
	if p, ok := c.modes[mode]; ok {
		p.EffortCeiling = copyPtr(p.EffortCeiling)
		return p
	}
	return c.Policy()
}
func (c *Catalog) State() StateConfig              { return c.state }
func (c *Catalog) Turn() TurnConfig                { return TurnConfig{slices.Clone(c.turn.HarnessPrefixes)} }
func (c *Catalog) Holds() map[string]time.Duration { return maps.Clone(c.holds) }
func (c *Catalog) Classifier() ClassifierConfig    { return c.classifier.clone() }
func (c *Catalog) Cache() CacheConfig              { return c.cache.clone() }

// CacheFor returns the effective cache configuration of a catalog model.
func (c *Catalog) CacheFor(alias contract.CatalogName) CacheConfig {
	if override := c.models[alias].Cache; override != nil {
		return override.clone()
	}
	return c.Cache()
}

func (v CacheConfig) clone() CacheConfig {
	v.WriteMultiplier = maps.Clone(v.WriteMultiplier)
	v.TTLMS = maps.Clone(v.TTLMS)
	return v
}

// CapabilityWarnings describes missing Auto adequacy values once per catalog load.
func (c *Catalog) CapabilityWarnings() []Fault {
	if c.Rollout().Engine != contract.RolloutAuto {
		return nil
	}
	var warnings []Fault
	for _, alias := range c.core.CandidateOrder {
		m := c.models[alias]
		for _, effort := range slices.Sorted(maps.Keys(m.Efforts)) {
			p := at(at(at("/models", string(alias)), "capability"), string(effort))
			capability := m.Capability[effort]
			if capability.Default == nil {
				warnings = append(warnings, Fault{Path: at(p, "default"), Msg: "missing effort default; using lowest route tier rank or zero if unrouted"})
			}
			if c.ActivityRouting() != contract.ActivityRoutingOn {
				continue
			}
			for _, act := range [...]contract.Activity{contract.ActivityCode, contract.ActivityDebug, contract.ActivityExplore, contract.ActivityPlan, contract.ActivityReview, contract.ActivityOps, contract.ActivityDocs} {
				if _, ok := capability.Activities[act]; !ok {
					warnings = append(warnings, Fault{Path: at(p, string(act)), Msg: "missing activity rating; using effort default or route tier rank"})
				}
			}
		}
	}
	return warnings
}

func (c *Catalog) Fallbacks(alias contract.CatalogName) []Fallback {
	out := slices.Clone(c.fallbacks[alias])
	for i := range out {
		out[i].Effort = copyPtr(out[i].Effort)
	}
	return out
}

func copyPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func Parse(data []byte) (*Catalog, error) {
	d := new(decoder)
	value, ok := contract.DecodeJSONTree(data, d.fault)
	var c *Catalog
	if ok {
		c = defaults()
		d.load(c, d.object("", value))
	}
	if len(d.faults) > 0 {
		slices.SortFunc(d.faults, func(a, b Fault) int {
			if n := strings.Compare(a.Path, b.Path); n != 0 {
				return n
			}
			return strings.Compare(a.Msg, b.Msg)
		})
		return nil, &FaultError{d.faults}
	}
	sum := sha256.Sum256(data)
	c.version = hex.EncodeToString(sum[:])
	slices.Sort(c.Ignored)
	return c, nil
}

// Holder publishes a checked catalog without replacing the last good snapshot on failure.
type Holder struct {
	mu      sync.RWMutex
	current map[string]*Catalog
}

func NewHolder() *Holder { return &Holder{current: make(map[string]*Catalog)} }

func (h *Holder) Update(tenant string, data []byte) error {
	c, err := Parse(data)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.current[tenant] = c
	return nil
}

func (h *Holder) Get(tenant string) (*Catalog, bool) {
	h.mu.RLock()
	c, ok := h.current[tenant]
	h.mu.RUnlock()
	if !ok {
		return nil, false
	}
	snapshot := *c
	snapshot.Ignored = slices.Clone(c.Ignored)
	return &snapshot, true
}
