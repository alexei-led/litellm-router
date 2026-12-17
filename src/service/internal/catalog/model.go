package catalog

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

type Model struct {
	ID, GatewayModel, Provider, Domain contract.CatalogName
	Account                            *contract.CatalogName
	Efforts                            map[contract.Effort]PatchValues
	Prices                             Prices
	Cache                              *CacheConfig `json:",omitempty"`
	TierCapability                     float64      `json:",omitempty"`
	ContextWindow                      *int
	Billing                            contract.Billing
	Strength                           *float64
	Capability                         map[contract.Effort]Capability
	OutputScale                        map[contract.Effort]float64 `json:",omitempty"`
	AutoUse                            map[contract.Mode]string
	ImageInput, RequiresOwnHistory     bool
}

type PatchValues map[contract.PatchPath]json.RawMessage

type Prices struct {
	Input, Output, CacheRead *float64
	LongContext              *LongContextPrice
	OffPeak                  *OffPeakPrice
}
type LongContextPrice struct {
	Above      int
	Multiplier float64
}
type OffPeakPrice struct {
	Multiplier   float64
	PeakDays     []int
	PeakHoursUTC [][2]int
}
type Capability struct {
	Default    *float64
	Activities map[contract.Activity]float64
}

// NativeEffortBeta names the Claude 5.5 routes covered by D66.
func (m Model) NativeEffortBeta() bool {
	return m.Provider == "anthropic" && (m.ID == "claude-opus-5-5" || m.ID == "claude-sonnet-5-5" || m.ID == "claude-haiku-5-5")
}

// CapabilityFor returns the resolved adequacy for a configured effort.
func (m Model) CapabilityFor(e contract.Effort, activity contract.Activity) float64 {
	capability := m.Capability[e]
	if value, ok := capability.Activities[activity]; ok {
		return value
	}
	if capability.Default != nil {
		return *capability.Default
	}
	return m.TierCapability
}

type Fallback struct {
	Model  contract.CatalogName
	Effort *contract.Effort
}

func (m Model) clone() Model {
	m.Account = copyPtr(m.Account)
	m.ContextWindow = copyPtr(m.ContextWindow)
	m.Strength = copyPtr(m.Strength)
	if m.Cache != nil {
		m.Cache = new(m.Cache.clone())
	}
	m.Prices.Input = copyPtr(m.Prices.Input)
	m.Prices.Output = copyPtr(m.Prices.Output)
	m.Prices.CacheRead = copyPtr(m.Prices.CacheRead)
	m.Prices.LongContext = copyPtr(m.Prices.LongContext)
	if p := copyPtr(m.Prices.OffPeak); p != nil {
		p.PeakDays = slices.Clone(p.PeakDays)
		p.PeakHoursUTC = slices.Clone(p.PeakHoursUTC)
		m.Prices.OffPeak = p
	}
	m.AutoUse = maps.Clone(m.AutoUse)
	m.OutputScale = maps.Clone(m.OutputScale)
	m.Capability = maps.Clone(m.Capability)
	for e, v := range m.Capability {
		m.Capability[e] = Capability{copyPtr(v.Default), maps.Clone(v.Activities)}
	}
	m.Efforts = maps.Clone(m.Efforts)
	for e, v := range m.Efforts {
		v = maps.Clone(v)
		for k, b := range v {
			v[k] = bytes.Clone(b)
		}
		m.Efforts[e] = v
	}
	return m
}

func parseModel(o object) Model {
	var wire contract.CatalogModel
	field(o, "id", true, &wire.ID, identifier[contract.CatalogName])
	field(o, "gateway_model", true, &wire.GatewayModel, identifier[contract.CatalogName])
	field(o, "provider", true, &wire.Provider, identifier[contract.CatalogName])
	field(o, "domain", false, &wire.Domain, optional(identifier[contract.CatalogName]))
	field(o, "account", false, &wire.Account, optional(identifier[contract.CatalogName]))
	m := Model{ID: wire.ID, GatewayModel: wire.GatewayModel, Provider: wire.Provider, Domain: wire.Provider, Account: wire.Account}
	if wire.Domain != nil {
		m.Domain = *wire.Domain
	}
	o.child("efforts", true, func(path string, v any) {
		obj := o.d.object(path, v)
		if obj.fields != nil && len(obj.fields) == 0 {
			o.d.fault(path, "expected at least one effort")
		}
		m.Efforts = make(map[contract.Effort]PatchValues, len(obj.fields))
		for k, x := range obj.fields {
			p := at(path, k)
			effort := enumValue(contract.Effort.IsValid)(o.d, p, k)
			m.Efforts[effort] = parsePatch(o.d.object(p, x))
		}
	})
	field(o, "input", false, &m.Prices.Input, optional(nonnegative))
	field(o, "output", false, &m.Prices.Output, optional(nonnegative))
	field(o, "cacheRead", false, &m.Prices.CacheRead, optional(nonnegative))
	o.child("cache", false, func(path string, v any) {
		m.Cache = new(parseCache(o.d.object(path, v), defaultCache()))
	})
	o.child("longContext", false, func(path string, v any) {
		if v == nil {
			return
		}
		p := new(LongContextPrice)
		obj := o.d.object(path, v)
		field(obj, "above", true, &p.Above, intRange(1, math.MaxInt))
		field(obj, "multiplier", true, &p.Multiplier, positive)
		obj.finish()
		m.Prices.LongContext = p
	})
	o.child("offPeak", false, func(path string, v any) {
		if v != nil {
			m.Prices.OffPeak = parseOffPeak(o.d.object(path, v))
		}
	})
	field(o, "contextWindow", false, &m.ContextWindow, optional(intRange(0, math.MaxInt)))
	field(o, "billing", false, &m.Billing, enumValue(contract.Billing.IsValid))
	if m.Billing == contract.BillingPlan && m.Account == nil {
		o.d.fault(at(o.path, "account"), "required for billing: plan")
	}
	field(o, "strength", false, &m.Strength, optional(nonnegative))
	field(o, "imageInput", false, &m.ImageInput, boolean)
	field(o, "requiresOwnHistory", false, &m.RequiresOwnHistory, boolean)
	o.child("capability", false, func(path string, v any) { m.Capability = parseCapabilities(o.d.object(path, v), m.Efforts) })
	o.child("outputScale", false, func(path string, v any) {
		m.OutputScale = make(map[contract.Effort]float64)
		for key, value := range o.d.object(path, v).fields {
			p := at(path, key)
			effort := contract.Effort(key)
			if _, ok := m.Efforts[effort]; !ok {
				o.d.fault(p, "effort is not configured for model")
			}
			m.OutputScale[effort] = positive(o.d, p, value)
		}
	})
	o.child("autoUse", false, func(path string, v any) {
		m.AutoUse = make(map[contract.Mode]string)
		for k, x := range o.d.object(path, v).fields {
			p := at(path, k)
			mode := enumValue(contract.Mode.IsValid)(o.d, p, k)
			m.AutoUse[mode] = enumValue(func(s string) bool { return s == "never" || s == "recovery" })(o.d, p, x)
		}
	})
	o.finish()
	return m
}

func parsePatch(o object) PatchValues {
	out := make(PatchValues, len(o.fields))
	for key, v := range o.fields {
		path := at(o.path, key)
		p := enumValue(contract.PatchPath.IsValid)(o.d, path, key)
		if p == "" {
			continue
		}
		if v != nil {
			switch p {
			case contract.PathThinking:
				t := o.d.object(path, v)
				fields := t.fields
				t.fields = maps.Clone(fields)
				for _, k := range []string{"type", "display"} {
					t.child(k, false, func(p string, v any) { identifier[string](o.d, p, v) })
				}
				t.child("budget_tokens", false, func(p string, tokens any) {
					fields["budget_tokens"] = intRange(1, math.MaxInt)(o.d, p, tokens)
				})
				t.finish()
			case contract.PathThinkingType, contract.PathOutputConfigEffort:
				identifier[string](o.d, path, v)
			case contract.PathThinkingBudgetTokens:
				v = intRange(1, math.MaxInt)(o.d, path, v)
			}
		}
		raw, _ := json.Marshal(v) // all nodes come from the JSON token reader
		out[p] = raw
	}
	return out
}

func parseCapabilities(o object, efforts map[contract.Effort]PatchValues) map[contract.Effort]Capability {
	out := make(map[contract.Effort]Capability, len(o.fields))
	level := checked(number, func(n float64) bool { return 0 <= n && n <= 3 && math.Trunc(n*2) == n*2 }, "expected half-step from 0 to 3")
	for k, v := range o.fields {
		p := at(o.path, k)
		effort := contract.Effort(k)
		if _, ok := efforts[effort]; !ok {
			o.d.fault(p, "effort is not configured for model")
		}
		if fields, ok := v.(map[string]any); ok {
			a := Capability{Activities: make(map[contract.Activity]float64, len(fields))}
			for k, x := range fields {
				path := at(p, k)
				if k == "default" {
					a.Default = optional(level)(o.d, path, x)
					continue
				}
				col := enumValue(contract.Activity.IsColumn)(o.d, path, k)
				a.Activities[col] = level(o.d, path, x)
			}
			out[effort] = a
		} else {
			out[effort] = Capability{Default: optional(level)(o.d, p, v)}
		}
	}
	return out
}

func parseOffPeak(o object) *OffPeakPrice {
	p := new(OffPeakPrice)
	field(o, "multiplier", true, &p.Multiplier, positive)
	o.child("peakDays", true, func(path string, v any) {
		o.d.list(path, v, func(pth string, x any) { p.PeakDays = append(p.PeakDays, intRange(0, 6)(o.d, pth, x)) })
	})
	o.child("peakHoursUtc", true, func(path string, v any) {
		o.d.list(path, v, func(pth string, x any) {
			a, ok := x.([]any)
			if !ok || len(a) != 2 {
				o.d.fault(pth, "expected [from, to) hour range")
				return
			}
			before := len(o.d.faults)
			from := intRange(0, 24)(o.d, at(pth, "0"), a[0])
			to := intRange(0, 24)(o.d, at(pth, "1"), a[1])
			if len(o.d.faults) == before && from >= to {
				o.d.fault(pth, "expected from < to")
			}
			p.PeakHoursUTC = append(p.PeakHoursUTC, [2]int{from, to})
		})
	})
	o.finish()
	return p
}

func (d *decoder) loadFallbacks(c *Catalog, o object) {
	c.fallbacks = make(map[contract.CatalogName][]Fallback, len(o.fields))
	for name, chain := range o.fields {
		path := at(o.path, name)
		source := identifier[contract.CatalogName](d, path, name)
		primary, hasPrimary := c.models[source]
		if source != "" && !hasPrimary {
			d.fault(path, "source is not in models")
		}
		seen := make(map[contract.CatalogName]bool)
		d.list(path, chain, func(p string, v any) {
			name := identifier[string](d, p, v)
			if name == "" {
				return
			}
			// An entire declared alias wins over legacy alias@effort syntax.
			alias, suffix, qualified := name, "", false
			if _, ok := c.models[contract.CatalogName(name)]; !ok {
				alias, suffix, qualified = strings.Cut(name, "@")
			}
			target := contract.CatalogName(alias)
			m, ok := c.models[target]
			if !ok {
				d.fault(p, "target is not in models")
				return
			}
			if target == source {
				d.fault(p, "fallback targets itself")
			}
			if seen[target] {
				d.fault(p, "fallback target listed twice")
			}
			seen[target] = true
			fb := Fallback{Model: target}
			if qualified {
				e := contract.Effort(suffix)
				// An explicit legacy effort can only restate the primary's sole effort.
				if _, ok := primary.Efforts[e]; !ok || len(primary.Efforts) != 1 {
					d.fault(p, "fallback cannot change effort")
				} else {
					fb.Effort = &e
				}
			}
			if hasPrimary {
				if primary.Provider != m.Provider {
					d.fault(p, "fallback requires the same provider")
				}
				if primary.Domain != m.Domain {
					d.fault(p, "fallback requires the same signature domain")
				}
				for level, want := range primary.Efforts {
					have, ok := m.Efforts[level]
					if !ok || !maps.EqualFunc(want, have, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
						d.fault(p, "fallback patch differs at effort "+strconv.Quote(string(level)))
					}
				}
			}
			c.fallbacks[source] = append(c.fallbacks[source], fb)
		})
	}
}
