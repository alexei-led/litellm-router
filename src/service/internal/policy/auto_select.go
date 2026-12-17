package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

type autoCandidate struct {
	route         Selection
	replayed      contract.Effort
	capability    *float64
	cost          CostEstimate
	gate          contract.Reason
	incumbent     bool
	overCap       bool
	plan          bool
	accountHeld   bool
	returnUnknown bool
}

func (a autoPolicy) capability(s Selection) *float64 {
	m, _ := a.in.Catalog.Model(s.Alias)
	if _, ok := m.Efforts[s.Effort]; !ok {
		return nil
	}
	return new(m.CapabilityFor(s.Effort, a.activity))
}

func (a autoPolicy) autoGate(s Selection, recovery bool) contract.Reason {
	m, ok := a.in.Catalog.Model(s.Alias)
	if !ok {
		return contract.ReasonGateRejected
	}
	return a.autoGateModel(s, m, recovery)
}

func (a autoPolicy) autoGateModel(s Selection, m catalog.Model, recovery bool) contract.Reason {
	if rule := m.AutoUse[a.mode]; rule == "never" || rule == "recovery" && !recovery {
		return contract.ReasonGateRejected
	}
	return a.gateModel(s, m)
}

func (a autoPolicy) pinGate(recovery bool) contract.Reason {
	if a.hasPin && !a.hasMatchingPin() {
		return contract.ReasonGateRejected
	}
	return a.autoGate(a.current, recovery)
}

func (a autoPolicy) candidates(recovery, limitEffort bool) []autoCandidate {
	var out []autoCandidate
	// A reloaded group can keep its name but lose its signature domain.
	// A hold alone still allows the incumbent in the holds-ignored probe.
	invalidPin := a.hasPin && a.pinGate(recovery) == contract.ReasonGateRejected
	for _, alias := range a.in.Catalog.CandidateOrder() {
		m, _ := a.in.Catalog.Model(alias)
		for _, e := range [...]contract.Effort{contract.EffortNone, contract.EffortLow, contract.EffortMedium, contract.EffortHigh, contract.EffortXHigh, contract.EffortMax} {
			if _, ok := m.Efforts[e]; !ok {
				continue
			}
			s := Selection{Alias: alias, Model: m.GatewayModel, Effort: e, Domain: m.Domain}
			limited := limitEffort && a.p.EffortCeiling != nil
			if limited && effortRank(e) > effortRank(*a.p.EffortCeiling) {
				continue
			}
			c := autoCandidate{route: s, gate: a.autoGateModel(s, m, recovery)}
			comparison := a
			if c.gate == contract.ReasonHold && a.in.ReplayEffort != nil {
				// A held route contributes pressure only if it could actually serve without holds.
				comparison = a.withoutHolds()
			}
			effective := s
			if c.gate == "" || c.gate == contract.ReasonHold {
				if c.replayed = comparison.replayEffort(s, recovery, false); c.replayed != "" {
					effective.Effort = c.replayed
				}
				if limited && effortRank(effective.Effort) > effortRank(*a.p.EffortCeiling) {
					continue
				}
				c.cost = comparison.costFor(s, recovery, false)
			}
			c.capability = new(m.CapabilityFor(effective.Effort, a.activity))
			c.incumbent = !invalidPin && samePair(effective, a.current)
			if a.adaptive && a.hasPin && c.incumbent {
				stay := c.cost.Stay
				c.cost = CostEstimate{Stay: stay, Move: stay, Known: stay.Known}
			}
			// The actual and holds-ignored selections may disagree on whether the pin can stay.
			c.overCap = c.cost.Move.overCap(a.p.CashCapUSD)
			c.plan = m.Billing == contract.BillingPlan
			c.accountHeld = c.plan && m.Account != nil && a.in.HeldAccounts[string(*m.Account)].After(a.in.Now)
			out = append(out, c)
		}
	}
	return out
}

func (a autoPolicy) replayCapability(recovery bool) *float64 {
	s := a.current
	if effort := a.replayEffort(s, recovery, false); effort != "" && effort != s.Effort {
		s.Effort = effort
		return a.capability(s)
	}
	return a.currentCap
}

func (a autoPolicy) withoutHolds() autoPolicy {
	a.in.HeldModels, a.in.HeldAccounts = nil, nil
	return a
}

func requirement(demand float64, mode contract.Mode) float64 {
	switch mode {
	case contract.ModeCost:
		demand -= .5
	case contract.ModeQuality:
		demand += .5
	}
	return min(3, max(0, demand))
}

func capabilityRank(c *float64) float64 {
	if c == nil {
		return -1
	}
	return *c
}

func (c autoCandidate) eligible(ignoreHolds, limitCash bool) bool {
	return !(limitCash && c.overCap) && (c.gate == "" || ignoreHolds && c.gate == contract.ReasonHold)
}

// Keep ordinary Auto preferences separate from overrides and stronger-only searches.
func preferredTarget(candidates []autoCandidate, level float64, mode contract.Mode, ignoreHolds, limitCash bool) (*autoCandidate, string) {
	bestPlan, bestCredit := -1.0, -1.0
	pressure := false
	for _, c := range candidates {
		cap := capabilityRank(c.capability)
		if cap < level {
			continue
		}
		if !c.eligible(ignoreHolds, limitCash) {
			pressure = pressure || !ignoreHolds && c.accountHeld && c.eligible(true, limitCash)
			continue
		}
		if c.plan {
			bestPlan = max(bestPlan, cap)
		} else {
			bestCredit = max(bestCredit, cap)
		}
	}
	if bestPlan < level || bestCredit < level {
		return nil, ""
	}
	wantPlan, minCap, preference := true, level, "prefer-plan"
	switch {
	case mode == contract.ModeQuality && level >= 2.5 && max(bestPlan, bestCredit) >= level+.5:
		minCap, preference = level+.5, "quality-headroom"
		wantPlan = bestPlan >= minCap
	case mode == contract.ModeBalanced && pressure:
		wantPlan, preference = false, "plan-pressure"
	case mode == contract.ModeBalanced && level >= 2 && bestCredit >= bestPlan+1:
		wantPlan, minCap, preference = false, bestPlan+1, "credit-gap"
	}
	var best *autoCandidate
	for i := range candidates {
		c := &candidates[i]
		if c.plan == wantPlan && capabilityRank(c.capability) >= minCap && c.eligible(ignoreHolds, limitCash) && (best == nil || betterTarget(c, best, level)) {
			best = c
		}
	}
	return best, preference
}

func targetOf(candidates []autoCandidate, level float64, escalating, ignoreHolds, limitCash bool, current *float64) *autoCandidate {
	var best *autoCandidate
	for i := range candidates {
		c := &candidates[i]
		if !c.eligible(ignoreHolds, limitCash) {
			continue
		}
		cap := capabilityRank(c.capability)
		if escalating && (c.incumbent || c.capability == nil || cap <= capabilityRank(current) || current == nil && cap < level) {
			continue
		}
		if best == nil || betterTarget(c, best, level) {
			best = c
		}
	}
	return best
}

// Ranking the proposed incumbent as a cold move would charge its first write twice.
func (c autoCandidate) rankingArm() Arm {
	if c.incumbent && c.cost.Stay.Estimated {
		return c.cost.Stay
	}
	return c.cost.Move
}

func betterTarget(a, b *autoCandidate, level float64) bool {
	ac, bc := capabilityRank(a.capability), capabilityRank(b.capability)
	if (ac >= level) != (bc >= level) {
		return ac >= level
	}
	if ac < level && ac != bc {
		return ac > bc
	}
	aa, ba := a.rankingArm(), b.rankingArm()
	if aa.Known != ba.Known {
		return aa.Known
	}
	if aa.Known && aa.HorizonUSD != ba.HorizonUSD {
		return aa.HorizonUSD < ba.HorizonUSD
	}
	if a.incumbent != b.incumbent {
		return a.incumbent
	}
	if ac == bc && a.route.Model == b.route.Model && a.replayed != "" && a.replayed == b.replayed {
		// Only the matching nomination can acknowledge the stronger pair at selection.
		return a.route.Effort == a.replayed && b.route.Effort != b.replayed
	}
	return ac < bc
}

func (a autoPolicy) override(d Decision, tier int, keyword string, discount float64) Decision {
	if tier < 0 {
		return d
	}
	explicit := keyword == ""
	mode := a.mode
	if explicit {
		mode = contract.ModeBalanced
	}
	d.Outcome = "pinned"
	if !explicit {
		d.Outcome = keyword
	}
	level := requirement(max(0, float64(tier)-discount), mode)
	d.Auto.Demand, d.Auto.Requirement, d.Auto.DemandOutcome = uint8(tier), level, "pinned" // #nosec G115 -- tier is a four-tier index or comes from uint8 demand with bounded keyword adjustments.
	candidates := a.candidates(false, false)
	pinGate := a.pinGate(false)
	target := targetOf(candidates, level, false, false, !a.hasPin || pinGate != "", nil)
	s, cost, cashGate := a.overrideRoute(target, keyword, false)
	if containsHold(candidates) {
		prefer := targetOf(candidates, level, false, true, !a.hasPin || pinGate == contract.ReasonGateRejected, nil)
		unheld, _, _ := a.overrideRoute(prefer, keyword, true)
		if !samePair(s, unheld) {
			a.reason(&d, contract.ReasonHold)
		}
	}
	if target == nil {
		return a.noTarget(d, candidates, level)
	}
	if cashGate {
		d.Outcome = "cash-gate"
	}
	a.reportSelectionCost(&d, cost)
	return a.serve(d, s, tiers()[tier])
}

func (a autoPolicy) overrideRoute(target *autoCandidate, keyword string, ignoreHolds bool) (Selection, CostEstimate, bool) {
	if target == nil {
		return Selection{}, CostEstimate{}, false
	}
	if a.hasPin && !target.incumbent && target.overCap {
		return a.current, target.cost, true
	}
	s, cost := target.route, target.cost
	step := 0
	switch keyword {
	case "morethink":
		step = 1
	case "lessthink":
		step = -1
	}
	if step != 0 {
		moved := s
		moved.Effort = a.step(s, step)
		gate := a.autoGate(moved, false)
		if moved.Effort != s.Effort && (gate == "" || ignoreHolds && gate == contract.ReasonHold) {
			if movedCost := a.cost(moved); !movedCost.Move.overCap(a.p.CashCapUSD) {
				s, cost = moved, movedCost
			}
		}
	}
	return s, cost, false
}

func (a autoPolicy) noTarget(d Decision, candidates []autoCandidate, level float64) Decision {
	d.Outcome = "no-route"
	// Preserve the price that prevented selection, not one from a held route.
	if excluded := targetOf(candidates, level, false, false, false, nil); excluded != nil && excluded.overCap {
		a.reportSelectionCost(&d, excluded.cost)
	}
	if d.Reason != contract.ReasonHold {
		a.reason(&d, contract.ReasonGateRejected)
	}
	return d
}

func containsHold(candidates []autoCandidate) bool {
	return slices.ContainsFunc(candidates, func(c autoCandidate) bool { return c.gate == contract.ReasonHold })
}

func (a autoPolicy) reportSelectionCost(d *Decision, c CostEstimate) {
	d.Estimate = &Estimate{Cost: c}
	d.Estimated = d.Estimated || c.Move.Estimated || c.Stay.Estimated
	if c.Move.Known && !c.Known && d.Reason != contract.ReasonCostUnknown {
		d.note(contract.ReasonCostUnknown)
	}
	if !c.Move.Known {
		if d.Reason == contract.ReasonKeyword || d.Reason == contract.ReasonPinModel || d.Reason == contract.ReasonTmpRefit || d.Reason == contract.ReasonHold {
			d.note(contract.ReasonCostUnknown)
		} else {
			a.reason(d, contract.ReasonCostUnknown)
		}
	}
}

func (a autoPolicy) unknownTax(d *Decision, c CostEstimate) {
	if d.Reason == contract.ReasonHold {
		if !c.Known && a.hasPin || c.Move.PriceMissing {
			d.note(contract.ReasonCostUnknown)
		}
		return
	}
	a.unknown(d, c)
}

func (a autoPolicy) automaticTarget(candidates []autoCandidate, level float64, seeking, strongerOnly, ignoreHolds, limitCash bool) (*autoCandidate, string) {
	var c *autoCandidate
	var preference string
	if !seeking {
		c, preference = preferredTarget(candidates, level, a.mode, ignoreHolds, limitCash)
	}
	if c == nil {
		c = targetOf(candidates, level, strongerOnly, ignoreHolds, limitCash, a.currentCap)
		// A qualified plan and a qualified credit would have used preferredTarget.
		if a.adaptive && !limitCash && c != nil && !c.plan && c.route.Model != a.current.Model && capabilityRank(c.capability) >= level {
			c = a.roundTripTarget(candidates, c, level, ignoreHolds)
		}
	}
	if seeking || c == nil || capabilityRank(c.capability) < level || !c.plan && preference == "" {
		return c, ""
	}
	incumbent, _ := a.in.Catalog.Model(a.current.Alias)
	if a.currentCap != nil && requiresPreferenceSupport(preference) && *c.capability > *a.currentCap {
		return c, preference
	}
	if c.plan && incumbent.Billing != contract.BillingPlan && (a.currentCap != nil || a.advice != nil && a.advice.Tier.IsRated()) {
		return c, "prefer-plan"
	}
	if a.currentCap != nil && preference == "plan-pressure" && incumbent.Billing == contract.BillingPlan {
		return c, preference
	}
	return c, ""
}

// Compare once, before the ordinary move gates. Only the cold return is
// hypothetical; neither arm reported by the winner includes its reserve.
func (a autoPolicy) roundTripTarget(candidates []autoCandidate, away *autoCandidate, level float64, ignoreHolds bool) *autoCandidate {
	var local *autoCandidate
	for i := range candidates {
		c := &candidates[i]
		if c.route.Model != a.current.Model || c.plan || !c.eligible(ignoreHolds, !c.incumbent) || capabilityRank(c.capability) < level {
			continue
		}
		if local == nil || betterTarget(c, local, level) {
			local = c
		}
	}
	if local == nil || !local.cost.Move.Known || !away.cost.Move.Known {
		return away
	}
	cold, _ := a.costInput(local.route, false, false)
	cold.Observations, cold.ProposedStay, cold.Horizon = nil, false, 1
	arm := a.in.Cost(cold).Move
	if !arm.Known {
		fallback := *local
		fallback.returnUnknown = true
		return &fallback
	}
	reserve := positive(arm.FirstUSD - arm.SteadyUSD)
	if away.cost.Move.HorizonUSD+reserve < local.cost.Move.HorizonUSD {
		return away
	}
	return local
}

func requiresPreferenceSupport(preference string) bool {
	return preference == "credit-gap" || preference == "quality-headroom"
}

func (a autoPolicy) automatic(d Decision, r autoDemand, routed float64, bounded bool) Decision {
	pending := a.saved.EP.Value
	if r.changed {
		pending = nil
	}
	level := float64(r.raw) - r.discount(bounded, pending != nil)
	required := requirement(level, a.mode)
	d.Auto.Requirement = required
	staged := &contract.AutoPending{}
	if r.changed && d.Reason != contract.ReasonNoScope {
		staged.N, staged.Demand, staged.Headroom, staged.DemandCause = a.in.Scope.N, &r.raw, new(false), new(contract.DemandClassifier)
		if staged.N != nil {
			d.Auto.Pending = staged
		}
	}
	recovery := r.escalation != nil || r.held && a.fail.Esc != nil
	d.AutoRecovery = recovery
	seeking := r.escalation != nil || r.headroom || pending != nil
	a.adaptive = a.p.AdaptiveEconomics && a.in.Catalog.Rollout().State == contract.RolloutLive &&
		a.in.Scope.N != nil && (a.point == contract.ReasonNewAsk || a.point == contract.ReasonLineageReset) &&
		!seeking && !r.held && a.saved.FB.Value == nil && d.Auto.Advice != nil
	if a.adaptive && a.saved.Horizon != nil {
		samples := a.saved.Horizon.Samples[d.Auto.Advice.Phase]
		if len(samples) > 0 {
			ordered := slices.Clone(samples)
			slices.Sort(ordered)
			a.phaseHorizon = ordered[(len(ordered)-1)/2]
		}
	}
	candidates := a.candidates(recovery, !seeking)
	currentGate := a.pinGate(recovery)
	currentEligible := a.hasPin && currentGate == ""
	if currentEligible {
		a.currentCap = a.replayCapability(recovery)
	}
	strongerOnly := seeking && currentEligible
	target, preference := a.automaticTarget(candidates, required, seeking, strongerOnly, false, !currentEligible)
	hasHold := currentGate == contract.ReasonHold || containsHold(candidates)
	unheldPolicy, unheldCandidates := a, candidates
	if hasHold && a.in.ReplayEffort != nil {
		// Holds can also change which provider fallback is attached to a primary.
		unheldPolicy = a.withoutHolds()
		unheldPolicy.currentCap = unheldPolicy.replayCapability(recovery)
		unheldCandidates = unheldPolicy.candidates(recovery, !seeking)
	}
	if target == nil && !strongerOnly {
		if hasHold {
			unheldEligible := a.hasPin && currentGate != contract.ReasonGateRejected
			unheld, _ := unheldPolicy.automaticTarget(unheldCandidates, required, seeking, seeking && unheldEligible, true, !unheldEligible)
			if unheld != nil || seeking && unheldEligible && currentGate == contract.ReasonHold {
				a.reason(&d, contract.ReasonHold)
			}
		}
		return a.noTarget(d, candidates, required)
	}
	cat := a.fingerprint()
	cc := a.changeCause(cat)
	s := a.current
	accept := false
	if target == nil {
		d.Outcome, _ = a.decideAutoMove(&d, nil, r, routed, level, currentEligible, seeking, cc, "")
		if strongerOnly {
			d.Auto.EscalationSelection = AutoExhausted
		}
	} else {
		a.reportSelectionCost(&d, target.cost)
		if target.returnUnknown {
			a.reason(&d, contract.ReasonCostUnknown)
		}
		d.Outcome, accept = a.decideAutoMove(&d, target, r, routed, level, currentEligible, seeking, cc, preference)
		if accept {
			s = target.route
			if seeking && !target.incumbent && target.capability != nil && capabilityRank(target.capability) > capabilityRank(a.currentCap) {
				d.Auto.EscalationSelection = AutoStronger
			}
		} else if strongerOnly {
			d.Auto.EscalationSelection = AutoExhausted
		}
	}
	if hasHold {
		unheldEligible := a.hasPin && currentGate != contract.ReasonGateRejected
		prefer, unheldPreference := unheldPolicy.automaticTarget(unheldCandidates, required, seeking, seeking && unheldEligible, true, !unheldEligible)
		probe := Decision{Reason: d.Reason, Auto: d.Auto, Estimate: &Estimate{}}
		unheld := a.current
		_, moved := unheldPolicy.decideAutoMove(&probe, prefer, r, routed, level, unheldEligible, seeking, cc, unheldPreference)
		if moved {
			unheld = prefer.route
		}
		served, unheldServed := accept || currentEligible, moved || unheldEligible
		if served != unheldServed || served && !samePair(unheld, s) {
			a.reason(&d, contract.ReasonHold)
		}
	}
	if !accept && !currentEligible {
		if target == nil {
			return a.noTarget(d, candidates, required)
		}
		return d
	}
	// Preserve raw advice but do not acknowledge demand that only an effort
	// the tool loop cannot apply would have met.
	deferredDemand := !seeking && target != nil && capabilityRank(target.capability) < required &&
		slices.ContainsFunc(candidates, func(c autoCandidate) bool {
			return c.eligible(false, true) && c.replayed != "" && c.replayed != c.route.Effort &&
				capabilityRank(a.capability(c.route)) >= required
		})
	if d.Reason != contract.ReasonNoScope && !deferredDemand {
		staged.Change = &contract.AutoPendingChange{Mode: a.mode, Cat: a.proposalCatalog(cat)}
		if accept {
			staged.Accept = &level
			staged.FB = a.saved.FB.Value
			if !seeking {
				staged.Esc = pending
			}
		} else if level == routed {
			staged.Change.CC = cc
		}
		d.Auto.Pending = staged
	}
	return a.serve(d, s, tiers()[r.raw])
}

func (a autoPolicy) decideAutoMove(d *Decision, c *autoCandidate, r autoDemand, routed, level float64, currentEligible, seeking bool, cc *contract.ChangeCause, preference string) (string, bool) {
	if c == nil {
		if seeking && currentEligible {
			return string(AutoExhausted), false
		}
		return "no-route", false
	}
	if c.incumbent && currentEligible {
		return "same-route", true
	}
	if c.cost.Move.overCap(a.p.CashCapUSD) {
		return "cash-gate", false
	}
	if !currentEligible && a.saved.FB.Value == nil {
		return "forced", true
	}
	from, _ := a.comparisonModel()
	to, _ := a.in.Catalog.Model(c.route.Alias)
	cross := from.Provider != "" && from.Provider != to.Provider
	cheaper := c.cost.Known && c.cost.Move.HorizonUSD < c.cost.Stay.HorizonUSD
	stronger := c.capability != nil && capabilityRank(c.capability) > capabilityRank(a.currentCap)
	support := 0.0
	if a.advice != nil {
		support = mass(*a.advice, int(routed), true)
	}
	taxKnown := c.cost.Known || !a.hasPin
	upgrade := func(support float64) bool {
		d.Estimate.TaxUSD = c.cost.SwitchTaxUSD
		d.Estimate.Mass = support
		d.Estimate.Threshold = bar(a.p.UpgradeBase, a.p.UpgradeSlope, a.p.UpgradePivotUSD, c.cost.SwitchTaxUSD, taxKnown)
		a.unknownTax(d, c.cost)
		return support >= d.Estimate.Threshold
	}
	if cross && currentEligible {
		if cheaper || level < routed {
			if !c.cost.Known || c.cost.Stay.HorizonUSD-c.cost.Move.HorizonUSD <= float64(a.in.Catalog.Margin(a.mode))*c.cost.Stay.HorizonUSD {
				a.unknownTax(d, c.cost)
				return "margin-gate", false
			}
		}
		if stronger && level >= routed {
			raw := int(a.baseline)
			if a.saved.Demand != nil {
				raw = int(*a.saved.Demand)
			}
			votes := streak(r.votes, raw, true)
			d.Estimate.Streak = votes
			if !upgrade(support) || r.outcome != "jump" && votes < a.requiredUpgradeVotes() {
				return "upgrade-pending", false
			}
		}
	}
	if a.saved.FB.Value != nil {
		return "reentry", true
	}
	if seeking {
		return "escalation", true
	}
	if (preference == "" || level != routed) && a.saved.Demand == nil && a.vote.T == 0 && a.currentCap != nil && *a.currentCap < d.Auto.Requirement && capabilityRank(c.capability) >= d.Auto.Requirement {
		if preference != "" && a.openLoop && support < a.p.InLoopMoveBar {
			return "in-loop-pending", false
		}
		if upgrade(1) {
			return "startup", true
		}
		return "upgrade-pending", false
	}
	if level > routed {
		if a.openLoop && support < a.p.InLoopMoveBar {
			return "in-loop-pending", false
		}
		if upgrade(support) {
			return "upgrade", true
		}
		return "upgrade-pending", false
	}
	if level == routed && preference != "" {
		if r.held {
			return "hold", false
		}
		if a.vote.Dwell < uint64(a.p.MinDwellRequests) { // #nosec G115 -- Catalog validation rejects negative dwell.
			return "dwell-held", false
		}
		if a.sameTask(a.advice) && !a.downAllowed {
			return "downgrade-held", false
		}
		if a.openLoop {
			loopSupport := support
			if !stronger && a.advice != nil {
				loopSupport = mass(*a.advice, int(level), false)
			}
			if loopSupport < a.p.InLoopMoveBar {
				return "in-loop-pending", false
			}
		}
		if requiresPreferenceSupport(preference) && !upgrade(support) {
			return "upgrade-pending", false
		}
		return preference, true
	}
	if level < routed || cheaper && !stronger {
		if r.held {
			return "hold", false
		}
		tax := c.cost.DowngradeTaxUSD
		a.unknownTax(d, c.cost)
		d.Estimate.TaxUSD = tax
		if a.advice != nil {
			d.Estimate.Mass = mass(*a.advice, int(level), false)
		}
		if level < routed {
			d.Estimate.Threshold = bar(a.p.DowngradeMass, a.p.DowngradeSlope, a.p.DowngradePivotUSD, tax, taxKnown)
			if d.Estimate.Mass < d.Estimate.Threshold {
				return "downgrade-pending", false
			}
		}
		if a.vote.Dwell < uint64(a.p.MinDwellRequests) { // #nosec G115 -- Catalog policy validation bounds MinDwellRequests to [0, MaxInt].
			return "dwell-held", false
		}
		if (a.openLoop || a.in.Progress || a.advice != nil && float64(value(a.advice.Continuation.Value)) >= a.p.ContinuationMass) && !a.downAllowed {
			return "downgrade-held", false
		}
		if a.openLoop && d.Estimate.Mass < a.p.InLoopMoveBar {
			return "in-loop-pending", false
		}
		if level < routed {
			return "downgrade", true
		}
		if a.vote.M != 0 && (!taxKnown || tax > 0) {
			return "economics-pending", false
		}
		return "cheaper", true
	}
	if (stronger || c.capability == nil && a.currentCap != nil) && cc != nil {
		if a.openLoop {
			return "in-loop-pending", false
		}
		if upgrade(1) {
			return "explicit-up", true
		}
		return "upgrade-pending", false
	}
	return "no-evidence", false
}

// Keep a legacy identity only while an equivalent proposal can still settle.
// Once it drains, eligible live selections acknowledge the canonical identity.
func (a autoPolicy) proposalCatalog(canonical string) string {
	fence := a.saved.CE.Value
	if fence == nil || fence.Mode != a.mode || fence.Cat == canonical {
		return canonical
	}
	for _, pending := range a.in.Scope.Pend {
		if change := value(pending.A).Change; change != nil && change.CE == fence.N && a.matchesCatalog(fence.Cat, canonical) {
			return fence.Cat
		}
	}
	return canonical
}

func (a autoPolicy) changeCause(cat string) *contract.ChangeCause {
	if m := a.saved.Mode.Value; m != nil && *m != a.mode {
		return new(contract.ChangeMode)
	}
	if c := a.saved.Cat.Value; c != nil && !a.matchesCatalog(*c, cat) {
		return new(contract.ChangeCatalog)
	}
	return a.saved.CC.Value
}

type billingFingerprint uint8

const (
	currentSpelling billingFingerprint = iota
	explicitCredits
	implicitCredits
)

func (a autoPolicy) fingerprint() string { return a.catalogFingerprint(explicitCredits) }

// An older replica hashed the catalog's billing spelling. Also accept the
// all-implicit spelling so adding explicit credits during rollout is harmless.
func (a autoPolicy) matchesCatalog(saved, canonical string) bool {
	return saved == canonical || saved == a.catalogFingerprint(currentSpelling) || saved == a.catalogFingerprint(implicitCredits)
}

func (a autoPolicy) catalogFingerprint(spelling billingFingerprint) string {
	c := a.in.Catalog
	order := c.CandidateOrder()
	models := make(map[contract.CatalogName]catalog.Model, len(order))
	var allowed []contract.CatalogName
	for _, alias := range order {
		m, _ := c.Model(alias)
		if m.Billing != contract.BillingPlan {
			switch spelling {
			case explicitCredits:
				m.Billing = contract.BillingCredits
			case implicitCredits:
				m.Billing = ""
			}
		}
		models[alias] = m
		if slices.Contains(a.in.AllowedModels, string(m.GatewayModel)) {
			allowed = append(allowed, alias)
		}
	}
	// Catalog parsing normalizes raw patch JSON. Map keys are sorted by json.Marshal.
	// Candidate order is semantic (tie-break), unlike request allowlist order.
	raw, _ := json.Marshal([]any{models, order, c.Policy(), c.Cache(), c.ActivityRouting(), allowed,
		[]contract.Probability{c.Margin(contract.ModeCost), c.Margin(contract.ModeBalanced), c.Margin(contract.ModeQuality)},
		[]uint64{c.ActivityHorizonRequests(contract.ActivityCode), c.ActivityHorizonRequests(contract.ActivityDebug), c.ActivityHorizonRequests(contract.ActivityExplore), c.ActivityHorizonRequests(contract.ActivityPlan), c.ActivityHorizonRequests(contract.ActivityReview), c.ActivityHorizonRequests(contract.ActivityOps), c.ActivityHorizonRequests(contract.ActivityDocs)},
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
