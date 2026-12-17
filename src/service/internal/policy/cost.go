package policy

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

// CostFunc is the economic model for one stay/move comparison, independent of
// vote and compatibility rules. GatewayCost is the production default.
type CostFunc func(CostInput) CostEstimate

type CostInput struct {
	Catalog              *catalog.Catalog
	Stay, Move           Selection
	ProposedStay         bool
	Tokens               int
	MaxTokens            int64
	OutputEstimateTokens int
	Activity             contract.Activity
	Horizon              uint64
	DowngradeHorizon     int
	Now                  time.Time
	Observations         map[string]contract.CacheObservation
	Outputs              map[string]contract.OutputObservation
	Deployments          map[contract.CatalogName]string
	ReplayEffort         func(s Selection, move bool) contract.Effort
}

type CostEstimate struct {
	Stay, Move                    Arm
	Known                         bool // Both arms are priced. With no pin, policy normalizes this to Move.Known.
	SwitchTaxUSD, DowngradeTaxUSD float64
}

type Arm struct {
	Known, Warm, ColdWriteKnown                   bool
	Estimated, PriceMissing                       bool `json:",omitempty"`
	FirstUSD, SteadyUSD, HorizonUSD, ColdWriteUSD float64
}

// EstimatedInputTokens approximates input with four code points per token.
// Image bytes are excluded. This is not a provider token count.
func EstimatedInputTokens(v protocol.TurnView) int {
	chars := int64(v.TextChars) + int64(v.ToolsChars) + int64(v.ToolUseChars) + int64(v.ThinkingChars)
	if v.SystemChars != nil {
		chars += int64(max(*v.SystemChars, v.ProjectedSystemChars) - v.ProjectedSystemChars)
	}
	if v.ToolResultChars != nil {
		chars += int64(max(*v.ToolResultChars, v.ProjectedToolResultChars) - v.ProjectedToolResultChars)
	}
	// Five valid counts can exceed the native token range on 32-bit hosts.
	return int(min((chars+3)/4, int64(math.MaxInt)))
}

// CacheIdentity scopes measurements to the deployment and to effort unless
// that catalog explicitly shares cache across efforts.
func CacheIdentity(model catalog.Model, deployment string, effort contract.Effort, cache catalog.CacheConfig) string {
	if cache.EffortScope == "shared" {
		effort = ""
		if model.NativeEffortBeta() {
			// Distinguish D66 observations from older shared identities.
			effort = "per-message"
		}
	}
	return strings.Join([]string{string(model.Provider), string(model.GatewayModel), deployment, string(effort)}, "/")
}

// EffectiveEffortCache applies D66's cache scope only to requests that use replay.
func EffectiveEffortCache(m catalog.Model, cache catalog.CacheConfig, replay bool) catalog.CacheConfig {
	if m.NativeEffortBeta() {
		if replay {
			// Settlement uses the staged form even after an effortScope reload.
			cache.EffortScope = "shared"
		} else if cache.EffortScope == "shared" {
			cache.EffortScope = "separate"
		}
	}
	return cache
}

// OutputIdentity identifies a gateway group and effort independently of cache scope.
func OutputIdentity(model catalog.Model, effort contract.Effort) string {
	return contract.OutputIdentity(string(model.Provider), string(model.GatewayModel), string(effort))
}

func (a Arm) overCap(capUSD float64) bool {
	return a.ColdWriteKnown && a.ColdWriteUSD > capUSD
}

func (t table) cost(move Selection) CostEstimate {
	return t.costFor(move, false, false)
}

func (t table) costFor(move Selection, autoRecovery, standIn bool) CostEstimate {
	in, matchingPin := t.costInput(move, autoRecovery, standIn)
	c := t.in.Cost(in)
	if !matchingPin {
		c.Known = c.Move.Known
		c.SwitchTaxUSD, c.DowngradeTaxUSD = 0, 0
	}
	return c
}

func (t table) costInput(move Selection, autoRecovery, standIn bool) (CostInput, bool) {
	n := EstimatedInputTokens(t.in.View)
	if t.in.InputTokens != nil {
		n = *t.in.InputTokens
	}
	h := t.in.Catalog.ActivityHorizonRequests(t.activity)
	if h == 0 {
		h = uint64(t.phaseHorizon)
	}
	if h == 0 {
		h = uint64(t.p.DowngradeHorizonTurns) // #nosec G115 -- Catalog validation requires a positive downgrade horizon.
	}
	var stay Selection
	matchingPin := t.hasMatchingPin() && !(t.in.Point == contract.ReasonLineageReset && t.in.Scope.Pin == nil)
	if matchingPin {
		stay = t.pricedStay()
	}
	proposedStay := matchingPin && t.proposedPin
	return CostInput{
		Catalog: t.in.Catalog, Stay: stay, Move: move, ProposedStay: proposedStay,
		Tokens: n, MaxTokens: t.in.View.MaxTokens, OutputEstimateTokens: t.p.OutputEstimateTokens,
		Activity: t.activity, Horizon: h, DowngradeHorizon: t.p.DowngradeHorizonTurns, Now: t.in.Now,
		Observations: t.in.Scope.Cache, Outputs: t.in.Scope.Output, Deployments: t.in.Deployments,
		ReplayEffort: func(s Selection, moving bool) contract.Effort {
			return t.replayEffort(s, autoRecovery, standIn && moving)
		},
	}, matchingPin
}

// GatewayCost prices the projected input and measured or estimated output
// (contract §10). Explicit product rounding preserves move decisions.
func GatewayCost(in CostInput) CostEstimate {
	tokens := in.OutputEstimateTokens
	if tokens <= 0 {
		tokens = in.Catalog.Policy().OutputEstimateTokens
	}
	prior := volumeOf(float64(max(0, min(int64(tokens), in.MaxTokens))))
	stayModel, hasStay := in.Catalog.Model(in.Stay.Alias)
	moveModel, hasMove := in.Catalog.Model(in.Move.Alias)
	stayRoute, stayReplay := in.replayPrice(in.Stay, stayModel, false)
	moveRoute, moveReplay := in.replayPrice(in.Move, moveModel, true)
	stayOut := outputEstimate(in, stayRoute, stayModel, hasStay, prior, Selection{}, catalog.Model{}, false, outputVolume{})
	moveOut := outputEstimate(in, moveRoute, moveModel, hasMove, prior, stayRoute, stayModel, hasStay, stayOut)
	stay := arm(in, stayRoute, stayModel, hasStay, stayOut, false, stayReplay)
	move := arm(in, moveRoute, moveModel, hasMove, moveOut, true, moveReplay)
	c := CostEstimate{Stay: stay, Move: move, Known: stay.Known && move.Known}
	if c.Known {
		delta := move.FirstUSD - stay.FirstUSD
		c.SwitchTaxUSD = positive(delta)
		c.DowngradeTaxUSD = positive(delta + float64(float64(max(1, in.DowngradeHorizon)-1)*(move.SteadyUSD-stay.SteadyUSD)))
		if math.IsInf(c.DowngradeTaxUSD, 1) {
			// The ratio to the pivot is unknown when the tax cannot be represented.
			c.Known, c.DowngradeTaxUSD = false, 0
		}
	}
	return c
}

// outputVolume keeps scaled token counts representable until USD conversion.
type outputVolume struct {
	fraction float64
	exponent int
}

func volumeOf(n float64) outputVolume {
	fraction, exponent := math.Frexp(n)
	return outputVolume{fraction: fraction, exponent: exponent}
}

func (v outputVolume) value() float64 { return math.Ldexp(v.fraction, v.exponent) }

func outputEstimate(in CostInput, s Selection, m catalog.Model, ok bool, prior outputVolume, stay Selection, sourceModel catalog.Model, hasStay bool, stayOut outputVolume) outputVolume {
	if !ok {
		return prior
	}
	if len(in.Outputs) == 0 {
		if hasStay {
			return scaleOutput(stayOut, m.OutputScale[s.Effort], sourceModel.OutputScale[stay.Effort])
		}
		return scaleOutput(prior, m.OutputScale[s.Effort], m.OutputScale[contract.EffortHigh])
	}
	if sample, found := in.Outputs[OutputIdentity(m, s.Effort)]; found {
		return volumeOf(float64(sample.Out))
	}
	var latest contract.OutputObservation
	var source contract.Effort
	var chosen string
	for _, effort := range [...]contract.Effort{contract.EffortNone, contract.EffortLow, contract.EffortMedium, contract.EffortHigh, contract.EffortXHigh, contract.EffortMax} {
		if effort == s.Effort {
			continue
		}
		key := OutputIdentity(m, effort)
		if sample, found := in.Outputs[key]; found && (chosen == "" || sample.At > latest.At || sample.At == latest.At && key < chosen) {
			latest, source, chosen = sample, effort, key
		}
	}
	if chosen != "" {
		return scaleOutput(volumeOf(float64(latest.Out)), m.OutputScale[s.Effort], m.OutputScale[source])
	}
	if hasStay {
		return scaleOutput(stayOut, m.OutputScale[s.Effort], sourceModel.OutputScale[stay.Effort])
	}
	return scaleOutput(prior, m.OutputScale[s.Effort], m.OutputScale[contract.EffortHigh])
}

func scaleOutput(out outputVolume, target, source float64) outputVolume {
	if target > 0 && source > 0 && target != source {
		targetFraction, targetExponent := math.Frexp(target)
		sourceFraction, sourceExponent := math.Frexp(source)
		ratio := targetFraction / sourceFraction
		remainder := math.FMA(-ratio, sourceFraction, targetFraction)
		product := out.fraction * ratio
		correction := math.FMA(out.fraction, ratio, -product) + out.fraction*(remainder/sourceFraction)
		fraction, adjustment := math.Frexp(product + correction)
		return outputVolume{fraction: fraction, exponent: out.exponent + targetExponent - sourceExponent + adjustment}
	}
	return out
}

func (in CostInput) replayPrice(s Selection, m catalog.Model, move bool) (Selection, bool) {
	if in.ReplayEffort != nil && m.NativeEffortBeta() {
		if effort := in.ReplayEffort(s, move); effort != "" {
			s.Effort = effort
			return s, true
		}
	}
	return s, false
}

func arm(in CostInput, s Selection, m catalog.Model, ok bool, out outputVolume, move, replay bool) Arm {
	if !ok || in.Tokens < 0 {
		return Arm{}
	}
	cache := EffectiveEffortCache(m, in.Catalog.CacheFor(s.Alias), replay)
	key := CacheIdentity(m, in.Deployments[s.Alias], s.Effort, cache)
	obs, observed := in.Observations[key]
	if m.Billing == contract.BillingPlan {
		// Included usage consumes quota, but has no marginal token or cache-write charge.
		return Arm{Known: true, ColdWriteKnown: true}
	}
	now := in.Now.UnixMilli()
	writes := cache.Mode == "explicit" || cache.Mode == "automatic"
	reads := writes && m.Prices.CacheRead != nil
	// State has no TTL class. Use the shorter configured 5m arm.
	unknownScope := reads && cache.EffortScope != "shared" && cache.EffortScope != "separate"
	warm := reads && !unknownScope && observed && obs.Reads > 0 && now >= 0 && uint64(now) >= obs.At && float64(uint64(now)-obs.At) < cache.TTLMS["5m"]-cache.WarmMarginMS
	a := Arm{Warm: warm, PriceMissing: m.Prices.Input == nil || m.Prices.Output == nil}
	if m.Prices.Input == nil {
		return a
	}
	longMult, offMult := rateMultipliers(m.Prices, in.Tokens, in.Now)
	mult := longMult * offMult
	input := *m.Prices.Input * float64(in.Tokens) * mult / 1e6
	write := input
	if cache.Mode == "explicit" {
		for _, k := range cache.WriteMultiplier {
			write = max(write, input*k)
		}
	}
	estimatedStay := !move && in.ProposedStay && !observed
	if writes && !warm && !estimatedStay {
		a.ColdWriteKnown, a.ColdWriteUSD = true, write
	}
	// An unobserved proposed stay uses the same list prices as a new move.
	if a.PriceMissing || !estimatedStay && (!move && cache.Mode == "" || unknownScope && (!move || observed)) {
		return a
	}
	tokens := out.value()
	product := *m.Prices.Output * tokens
	output := product * mult / 1e6
	if math.IsInf(output, 0) || math.IsNaN(output) || (math.Abs(product) < 0x1p-1022 || math.Abs(tokens) < 0x1p-1022) && *m.Prices.Output != 0 && out.fraction != 0 || math.Abs(mult) < 0x1p-1022 || math.IsInf(mult, 0) {
		f1, e1 := math.Frexp(*m.Prices.Output)
		f2, e2 := math.Frexp(longMult)
		f3, e3 := math.Frexp(offMult)
		f4, e4 := math.Frexp(1e6)
		output = math.Ldexp(f1*out.fraction*f2*f3/f4, e1+out.exponent+e2+e3-e4)
	}
	if math.IsInf(output, 0) || math.IsNaN(output) {
		return a
	}
	first, steady := write, input
	if reads {
		steady = *m.Prices.CacheRead * float64(in.Tokens) * mult / 1e6
		if warm {
			prefix := float64(min(obs.Reads, uint64(in.Tokens)))
			first = (float64(*m.Prices.CacheRead*prefix) + float64(*m.Prices.Input*(float64(in.Tokens)-prefix))) * mult / 1e6
		}
	}
	if estimatedStay {
		// The selected request paid the cold write. This is not a measured read.
		first = steady
	}
	a.FirstUSD = first + output
	a.SteadyUSD = steady + output
	a.HorizonUSD = a.FirstUSD + float64(float64(max(1, in.Horizon)-1)*a.SteadyUSD)
	if math.IsInf(a.FirstUSD, 0) || math.IsInf(a.SteadyUSD, 0) || math.IsInf(a.HorizonUSD, 0) || math.IsNaN(a.HorizonUSD) {
		return Arm{Warm: warm, PriceMissing: a.PriceMissing, ColdWriteKnown: a.ColdWriteKnown, ColdWriteUSD: a.ColdWriteUSD}
	}
	a.Known, a.Estimated = true, estimatedStay || move && !observed
	return a
}

func rateMultipliers(p catalog.Prices, n int, now time.Time) (float64, float64) {
	long, offPeak := 1.0, 1.0
	if p.LongContext != nil && n > p.LongContext.Above {
		long = p.LongContext.Multiplier
	}
	if off := p.OffPeak; off != nil && !now.IsZero() {
		u := now.UTC()
		h := u.Hour()
		peak := slices.Contains(off.PeakDays, int(u.Weekday())) && slices.ContainsFunc(off.PeakHoursUTC, func(r [2]int) bool { return h >= r[0] && h < r[1] })
		if !peak {
			offPeak = off.Multiplier
		}
	}
	return long, offPeak
}
