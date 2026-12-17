package policy

import (
	"slices"
	"strings"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

const pinPrefix = "router/pin-"

func stringsAfterPin(name string) string {
	s, ok := strings.CutPrefix(name, pinPrefix)
	if ok {
		return s
	}
	return ""
}

func detectKeyword(v protocol.TurnView) *protocol.KeywordStrip {
	m, ok := v.Last()
	if !ok || m.Role != "user" {
		return nil
	}
	for _, p := range m.Parts {
		if p.Kind != protocol.KindText {
			continue
		}
		word, _, _ := strings.Cut(p.Text, " ")
		switch strings.ToLower(word) {
		case "morethink", "lessthink", "highthink", "lowthink", "maxthink", "nothink":
			return &protocol.KeywordStrip{Ordinal: m.Ordinal, Keyword: word}
		}
		return nil
	}
	return nil
}
func (t table) overrideAndFinish(d Decision, s Selection, k *protocol.KeywordStrip) Decision {
	if k != nil {
		d.Keyword, d.SuppressPolicy, d.Vote, d.CanVote = k, true, nil, false
		if d.Escalation != nil {
			d.Escalation.Consumed = false
			d.Escalation.Hold = 0
		}
		d.Outcome = strings.ToLower(k.Keyword)
		t.reason(&d, contract.ReasonKeyword)
		tier := max(0, rank(s.Tier))
		switch d.Outcome {
		case "highthink":
			s = t.route(min(tier+1, 3))
		case "lowthink":
			s = t.route(max(tier-1, 0))
		case "maxthink":
			s = t.route(3)
		case "nothink":
			s = t.route(0)
		case "morethink":
			s.Effort = t.step(s, 1)
		case "lessthink":
			s.Effort = t.step(s, -1)
		}
	}
	return t.finish(d, s)
}
func (t table) base(i int, a contract.Activity) Selection {
	tier := tiers()[i]
	r, _ := t.in.Catalog.Route(tier, a)
	return t.selection(r.Model, r.Effort, tier)
}
func (t table) selection(a contract.CatalogName, e contract.Effort, tier contract.Tier) Selection {
	gateway, domain, _ := t.in.Catalog.ModelIdentity(a)
	return Selection{Alias: a, Model: gateway, Effort: e, Domain: domain, Tier: tier}
}
func (t table) route(i int) Selection {
	r := t.base(i, t.activity)
	if i == 0 || t.mode == contract.ModeBalanced {
		return r
	}
	if t.mode == contract.ModeCost {
		if i < 3 {
			below := t.base(i-1, t.activity)
			if i == 1 {
				below = t.base(i, "")
			}
			if below.Alias != r.Alias && t.cheaper(below.Alias, r.Alias) {
				return withTier(below, r.Tier)
			}
		}
		r.Effort = t.step(r, -1)
		return r
	}
	e := t.step(r, 1)
	if r.Alias == t.base(0, "").Alias && (effortRank(r.Effort) > effortRank(contract.EffortHigh) || effortRank(e) > effortRank(contract.EffortHigh)) {
		return r
	}
	if e != r.Effort {
		r.Effort = e
		return r
	}
	return withTier(t.base(min(i+1, 3), t.activity), r.Tier)
}
func withTier(r Selection, tier contract.Tier) Selection { r.Tier = tier; return r }
func effortRank(e contract.Effort) int {
	return slices.Index([]contract.Effort{"none", "low", "medium", "high", "xhigh", "max"}, e)
}
func (t table) step(r Selection, d int) contract.Effort {
	m, _ := t.in.Catalog.Model(r.Alias)
	options := [...]contract.Effort{"none", "low", "medium", "high", "xhigh", "max"}
	for i := effortRank(r.Effort) + d; i >= 0 && i < len(options); i += d {
		if _, ok := m.Efforts[options[i]]; ok {
			return options[i]
		}
	}
	return r.Effort
}
func (t table) cheaper(a, b contract.CatalogName) bool {
	x, _ := t.in.Catalog.Model(a)
	y, _ := t.in.Catalog.Model(b)
	xRead, yRead := x.Prices.CacheRead, y.Prices.CacheRead
	if xRead == nil {
		xRead = x.Prices.Input
	}
	if yRead == nil {
		yRead = y.Prices.Input
	}
	if xRead != nil && yRead != nil && *xRead != *yRead {
		return *xRead < *yRead
	}
	return x.Prices.Input != nil && y.Prices.Input != nil && *x.Prices.Input < *y.Prices.Input
}
func (t table) strength(a, b Selection) int {
	if a.Alias != b.Alias {
		x, _ := t.in.Catalog.Model(a.Alias)
		y, _ := t.in.Catalog.Model(b.Alias)
		if x.Strength == nil || y.Strength == nil {
			return 0
		}
		if d := sign(*x.Strength - *y.Strength); d != 0 {
			return d
		}
	}
	return sign(float64(effortRank(a.Effort) - effortRank(b.Effort)))
}
func (t table) pinned(p *contract.Pin) Selection {
	r := Selection{Model: contract.CatalogName(p.M), Domain: contract.CatalogName(p.D), Effort: contract.Effort(p.E)}
	if alias, ok := t.in.Catalog.AliasForGroup(r.Model); ok {
		r.Alias = alias
		if !t.openLoop {
			_, r.Domain, _ = t.in.Catalog.ModelIdentity(alias)
		}
	}
	r.Tier = t.resolveTier(r, value(p.Tier))
	return r
}

// A remapped group is still a candidate, but is no longer the saved request.
func (t table) providerRemapped(s Selection, saved string) bool {
	if saved == "" { // Old pins did not store a provider.
		return false
	}
	provider, found := t.in.Catalog.ModelProvider(s.Alias)
	return found && string(provider) != saved
}

func (t table) hasMatchingPin() bool {
	return t.hasPin && !t.providerRemapped(t.current, t.pinProvider)
}

// RetierTable restores the Table tier for the pair that will actually serve.
func RetierTable(in Input, activity contract.Activity, s Selection) Selection {
	t := startDecision(in, true, contract.RolloutTable)
	t.activity = activity
	s.Tier = t.resolveTier(s, s.Tier)
	return s
}

func (t table) resolveTier(s Selection, preferred contract.Tier) contract.Tier {
	if n := rank(preferred); n >= 0 && samePair(s, t.route(n)) {
		return preferred
	}
	for i := 3; i >= 0; i-- {
		if samePair(s, t.route(i)) {
			return tiers()[i]
		}
	}
	return ""
}
func (t table) comparisonModel() (catalog.Model, bool) {
	if t.openLoop && t.in.Scope.Run != nil {
		run := t.in.Scope.Run
		var first catalog.Model
		for _, alias := range t.in.Catalog.CandidateOrder() {
			m, _ := t.in.Catalog.Model(alias)
			if string(m.Domain) != run.D {
				continue
			}
			if string(m.GatewayModel) == run.M {
				return m, true
			}
			if first.GatewayModel == "" {
				first = m
			}
		}
		return first, first.GatewayModel != ""
	}
	if t.hasPin {
		if m, ok := t.in.Catalog.Model(t.current.Alias); ok {
			return m, true
		}
	}
	// Without a catalog entry for the pin, the alias default is the only
	// known serving provider for a compatibility comparison.
	if group, ok := t.in.Catalog.AliasDefault(t.in.RequestedModel); ok {
		for _, alias := range t.in.Catalog.CandidateOrder() {
			if m, ok := t.in.Catalog.Model(alias); ok && m.GatewayModel == group {
				return m, true
			}
		}
	}
	return catalog.Model{}, false
}

// HistoryCompatible checks whether a group can reuse another group's
// thinking history. Provider approval and other route gates are separate.
func HistoryCompatible(from, to catalog.Model) bool {
	return from.Domain != "" && from.Domain == to.Domain &&
		(from.GatewayModel == to.GatewayModel || !from.RequiresOwnHistory && !to.RequiresOwnHistory)
}

// OpenLoopCompatible also keeps the continuation on its original provider.
func OpenLoopCompatible(from, to catalog.Model) bool {
	return from.Provider != "" && from.Provider == to.Provider && HistoryCompatible(from, to)
}

func (t table) compatible(s Selection) bool {
	m, ok := t.in.Catalog.Model(s.Alias)
	return ok && t.compatibleModel(s, m)
}

func (t table) compatibleModel(s Selection, m catalog.Model) bool {
	if !slices.Contains(t.in.AllowedModels, string(m.GatewayModel)) || t.in.View.HasImages && !m.ImageInput {
		return false
	}
	if _, ok := m.Efforts[s.Effort]; !ok && !(s.Effort == "" && value(t.in.Scope.Lin).Recover) || s.Domain != "" && s.Domain != m.Domain {
		return false
	}
	tokens := value(t.in.InputTokens)
	if t.in.InputTokens == nil {
		tokens = EstimatedInputTokens(t.in.View)
	}
	if m.ContextWindow == nil || float64(tokens)+float64(t.in.View.MaxTokens) > .8*float64(*m.ContextWindow) {
		return false
	}
	return t.historyGate(m)
}

// EligibleRecoveryRoute rechecks the saved opening route without choosing a new
// model or requiring a catalog effort from a thinking-off request.
func EligibleRecoveryRoute(in Input, s Selection) bool {
	in.Point, in.Turn = contract.ReasonPinned, turn.Continuation
	return EligibleReplayRoute(in, Decision{}, s, false)
}

// EligibleReplayRoute rechecks a substituted effort in the original decision context.
func EligibleReplayRoute(in Input, d Decision, s Selection, fallback bool) bool {
	if in.Catalog.Rollout().Engine == contract.RolloutAuto {
		a := newAuto(in, true)
		if fallback {
			// Auto and Table both select provider fallbacks through the table gate.
			return a.gate(s) == ""
		}
		return a.autoGate(s, d.AutoRecovery || a.fail.Esc != nil && a.vote.T <= a.fail.Hold) == ""
	}
	t := startDecision(in, true, contract.RolloutTable)
	t.activity = d.Activity
	return t.gate(s) == ""
}

func (t table) historyGate(m catalog.Model) bool {
	if t.openLoop {
		if run := t.in.Scope.Run; run != nil {
			return OpenLoopCompatible(catalog.Model{
				GatewayModel: contract.CatalogName(run.M), Domain: contract.CatalogName(run.D),
				Provider: contract.CatalogName(run.P), RequiresOwnHistory: value(run.Own),
			}, m)
		}
		if tmp := value(t.in.Scope.Auto).Tmp.Value; tmp != nil && tmp.Pin != nil && t.in.Catalog.Rollout().Engine == contract.RolloutAuto {
			p := tmp.Pin
			return OpenLoopCompatible(catalog.Model{
				GatewayModel: contract.CatalogName(p.M), Domain: contract.CatalogName(p.D),
				Provider: contract.CatalogName(p.P), RequiresOwnHistory: value(p.Own),
			}, m)
		}
		if p := t.in.Scope.Pin; p != nil {
			return OpenLoopCompatible(catalog.Model{
				GatewayModel: contract.CatalogName(p.M), Domain: contract.CatalogName(p.D),
				Provider: contract.CatalogName(p.P), RequiresOwnHistory: value(p.Own),
			}, m)
		}
		return false
	}
	group, _ := t.in.Catalog.AliasDefault(t.in.RequestedModel)
	alias, _ := t.in.Catalog.AliasForGroup(group)
	def, _ := t.in.Catalog.Model(alias)
	if t.in.Point == contract.ReasonNoScope && !HistoryCompatible(def, m) {
		return false
	}
	origin := contract.HistoryOrigin{P: string(def.Provider), Own: new(def.RequiresOwnHistory)}
	if lin := t.in.Scope.Lin; lin != nil && lin.Origin != nil {
		origin = *lin.Origin
	} else if run := t.in.Scope.Run; run != nil {
		origin = contract.HistoryOrigin{P: run.P, Own: run.Own}
	} else if pin := t.in.Scope.Pin; pin != nil {
		origin = contract.HistoryOrigin{P: pin.P, Own: pin.Own}
	}
	if origin.Unknown {
		if m.RequiresOwnHistory {
			return false
		}
		alias, _ := t.in.Catalog.AliasForGroup(m.GatewayModel)
		for _, fb := range t.in.Catalog.Fallbacks(alias) {
			if target, _ := t.in.Catalog.Model(fb.Model); target.RequiresOwnHistory {
				return false
			}
		}
	}
	if origin.P == string(m.Provider) {
		return true
	}
	if t.in.View.HasAssistant() && (origin.P == "" || origin.Own == nil || *origin.Own || m.RequiresOwnHistory) {
		return false
	}
	return !slices.Contains(t.in.DeniedPairs, ProviderPair{contract.CatalogName(origin.P), m.Provider})
}

func (t table) gate(s Selection) contract.Reason {
	m, ok := t.in.Catalog.Model(s.Alias)
	if !ok {
		return contract.ReasonGateRejected
	}
	return t.gateModel(s, m)
}

func (t table) gateModel(s Selection, m catalog.Model) contract.Reason {
	if !t.compatibleModel(s, m) {
		return contract.ReasonGateRejected
	}
	if t.in.HeldModels[string(s.Alias)].After(t.in.Now) || t.in.HeldModels[string(s.Model)].After(t.in.Now) || (m.Account != nil && t.in.HeldAccounts[string(*m.Account)].After(t.in.Now)) {
		return contract.ReasonHold
	}
	return ""
}
func (t table) replayEffort(s Selection, autoRecovery, standIn bool) contract.Effort {
	if t.in.ReplayEffort == nil {
		return ""
	}
	var fb *Selection
	if !standIn {
		fb = t.fallback(s)
	}
	return t.in.ReplayEffort(t.in, Decision{Selected: &s, Fallback: fb, Activity: t.activity, AutoRecovery: autoRecovery})
}

func (t table) fallback(s Selection) *Selection {
	return t.firstFallback(s, func(r Selection) bool { return t.gate(r) == "" })
}

func (t table) firstFallback(s Selection, eligible func(Selection) bool) *Selection {
	for _, f := range t.in.Catalog.Fallbacks(s.Alias) {
		r := t.selection(f.Model, s.Effort, "")
		if !eligible(r) {
			continue
		}
		// Auto leaves this unset: settlement would promote it to pin.tier,
		// which can override demand on recovery from a held pin.
		if t.in.Catalog.Rollout().Engine == contract.RolloutTable {
			r.Tier = t.resolveTier(r, s.Tier)
		}
		return &r
	}
	return nil
}

// A retained domain can outlive its table route. Try catalog candidates
// only after the normal table tiers and configured fallback have failed.
func (t table) runAlternative(eligible func(Selection) bool) *Selection {
	run := t.in.Scope.Run
	if !t.openLoop || run == nil {
		return nil
	}
	for _, alias := range t.in.Catalog.CandidateOrder() {
		m, _ := t.in.Catalog.Model(alias)
		if string(m.Domain) != run.D {
			continue
		}
		for _, effort := range [...]contract.Effort{contract.Effort(run.E), contract.EffortNone, contract.EffortLow, contract.EffortMedium, contract.EffortHigh, contract.EffortXHigh, contract.EffortMax} {
			r := t.selection(alias, effort, "")
			if eligible(r) {
				r.Tier = t.resolveTier(r, "")
				return &r
			}
		}
	}
	return nil
}

func (t table) finish(d Decision, s Selection) Decision {
	matchingPin := t.hasMatchingPin()
	eligiblePin := matchingPin && t.gate(t.current) == ""
	gate := func(r Selection, standIn bool) (contract.Reason, *CostEstimate) {
		why := t.gate(r)
		// A held pin could stay without the hold, so the move cap does not
		// apply to it. With no eligible pin, check held alternatives on cost.
		if why == contract.ReasonGateRejected || matchingPin && samePair(r, t.current) || why == contract.ReasonHold && eligiblePin {
			return why, nil
		}
		cost := t.costFor(r, false, standIn)
		if cost.Move.overCap(t.p.CashCapUSD) {
			return contract.ReasonGateRejected, &cost
		}
		if why == contract.ReasonHold {
			return why, nil
		}
		return why, &cost
	}
	record := func(cost *CostEstimate, replace bool) {
		if replace {
			d.Estimate = nil
		}
		if cost == nil {
			return
		}
		if d.Estimate == nil {
			d.Estimate = &Estimate{Cost: *cost}
		}
		d.Estimated = d.Estimated || cost.Move.Estimated
		if !cost.Known && d.Reason != contract.ReasonCostUnknown {
			d.note(contract.ReasonCostUnknown)
		}
	}
	var rejected *CostEstimate
	rememberRejection := func(cost *CostEstimate) {
		if rejected == nil {
			rejected = cost
		}
	}
	recordExhausted := func() {
		if rejected != nil && d.Estimate != nil {
			d.Estimate.Cost = *rejected
		}
		record(rejected, false)
	}
	eligibleWithRole := func(r Selection, standIn bool) bool {
		why, cost := gate(r, standIn)
		if why != "" {
			rememberRejection(cost)
			return false
		}
		record(cost, true)
		return true
	}
	eligible := func(r Selection) bool { return eligibleWithRole(r, false) }
	why, cost := gate(s, false)
	if why == contract.ReasonGateRejected {
		rememberRejection(cost)
	}
	if why == "" || cost != nil {
		if !matchingPin && d.Estimate != nil && cost != nil {
			// Keep the vote evidence, but price the explicit route this decision would stage.
			d.Estimate.Cost = *cost
		}
		record(cost, d.SuppressPolicy)
	}
	if eligiblePin && why == contract.ReasonGateRejected && cost != nil {
		why, d.Outcome, s = "", "cash-gate", t.current
	}
	if why == contract.ReasonGateRejected {
		if eligiblePin {
			record(nil, true)
			s = t.current
		} else {
			// Find the first replacement that could serve without holds. If it
			// is held, use the normal stand-in search and suppress policy votes.
			replacement := func(r Selection) bool {
				gateReason, price := gate(r, false)
				switch gateReason {
				case "":
					record(price, true)
					return true
				case contract.ReasonHold:
					why = contract.ReasonHold
					return true
				case contract.ReasonGateRejected:
					rememberRejection(price)
				}
				return false
			}
			found := false
			for i := range tierCount {
				r := t.route(i)
				if replacement(r) {
					s, found = r, true
					break
				}
			}
			if !found {
				if alternate := t.runAlternative(replacement); alternate != nil {
					s, found = *alternate, true
				}
			}
			if !found {
				recordExhausted()
				d.Outcome = "gate-rejected"
				t.reason(&d, contract.ReasonGateRejected)
				return d
			}
		}
		d.note(contract.ReasonGateRejected)
	}
	if why == contract.ReasonHold {
		d.Outcome = "model-held"
		t.reason(&d, contract.ReasonHold)
		d.SuppressPolicy, d.Vote, d.CanVote = true, nil, false
		if d.Escalation != nil {
			if d.Escalation.Consumed && t.point == contract.ReasonEscalation {
				d.Clock = t.vote.T
			}
			d.Escalation.Consumed = false
			d.Escalation.Hold = 0
		}
		// A stand-in serves directly; it does not carry its own fallback.
		if fb := t.firstFallback(s, func(r Selection) bool { return eligibleWithRole(r, true) }); fb != nil {
			d.Selected = fb
			return d
		}
		i := rank(s.Tier)
		if i < 0 {
			i = t.incumbent
		}
		for delta := 0; delta < 4; delta++ {
			for side, j := range [2]int{i + delta, i - delta} {
				if j < 0 || j >= 4 || delta == 0 && side == 1 {
					continue
				}
				r := t.route(j)
				if eligible(r) {
					d.Selected = &r
					d.Fallback = t.fallback(r)
					return d
				}
			}
		}
		d.Selected = t.runAlternative(eligible)
		if d.Selected != nil {
			d.Fallback = t.fallback(*d.Selected)
		} else {
			recordExhausted()
		}
		return d
	}
	s.Tier = t.resolveTier(s, s.Tier)
	d.Selected = &s
	if retry := t.in.TableRetry; retry != nil && string(s.Model) == retry.M && contract.StateEffort(s.Effort) == retry.E && string(s.Domain) == retry.D {
		if retry.FB == nil {
			return d
		}
		for _, f := range t.in.Catalog.Fallbacks(s.Alias) {
			r := t.selection(f.Model, contract.Effort(retry.FB.E), value(retry.FB.Tier))
			if string(r.Model) == retry.FB.M && t.gate(r) == "" {
				d.Fallback = &r
				return d
			}
		}
	}
	d.Fallback = t.fallback(s)
	return d
}
