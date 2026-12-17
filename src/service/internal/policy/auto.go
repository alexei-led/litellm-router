package policy

import (
	"strings"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

// AutoInput supplies facts resolved by flow before selection.
// ObservationStart is the first message after the ask or last applied review.
// Reused is begin's exact pending reply, when present; never reprice that reply.
type AutoInput struct {
	DefaultEffort    contract.Effort
	ObservationStart int
	Reused           *contract.Pending
}

type AutoDecision struct {
	BaselineDemand      uint8
	IncumbentCapability *float64
	Advice              *AutoAdvice
	ToolActivity        contract.Activity
	Temporary           *contract.AutoTemporary
	EscalationSelection AutoEscalationSelection
	EscalationHoldTurns uint64
	Pending             *contract.AutoPending
	// Demand and Requirement are proposal diagnostics, not writes to state.
	Demand        uint8
	Requirement   float64
	DemandOutcome string
}

type AutoAdvice struct {
	Activity contract.Activity
	Phase    contract.PhaseChoice
}

type AutoEscalationSelection string

const (
	AutoStronger  AutoEscalationSelection = "stronger"
	AutoExhausted AutoEscalationSelection = "escalation-exhausted"
)

type autoPolicy struct {
	table
	adaptive   bool
	saved      contract.AutoState
	advice     *contract.ClassifierRating
	baseline   uint8
	currentCap *float64
}

// AutoBeginFacts holds the values for state.AutoBeginInput. The eligibility
// callback binds the current catalog, hold snapshot and continuation context.
type AutoBeginFacts struct {
	ExplicitTierPin   *contract.Tier
	Keyword           bool
	TemporaryEligible func(contract.Pending) bool
	ToolActivity      contract.Activity
}

func PrepareAutoBegin(in Input) AutoBeginFacts {
	var b AutoBeginFacts
	if t := contract.Tier(stringsAfterPin(in.RequestedModel)); t.IsRated() {
		b.ExplicitTierPin = &t
	}
	b.Keyword = in.Turn == turn.NewAsk && b.ExplicitTierPin == nil && detectKeyword(in.View) != nil
	b.ToolActivity = toolActivity(in)
	b.TemporaryEligible = func(p contract.Pending) bool {
		a := newAuto(in, true)
		a.incumbentRoute()
		tmp := a.saved.Tmp.Value
		if tmp != nil && tmp.Pin != nil {
			a.useTemporary(tmp.Pin)
		}
		selected := a.pinned(&contract.Pin{M: p.M, E: p.E, D: p.D})
		return !a.providerRemapped(selected, p.P) && a.autoGate(selected, false) == ""
	}
	return b
}

func toolActivity(in Input) contract.Activity {
	if in.Catalog.ActivityRouting() != contract.ActivityRoutingOn || in.Turn != turn.Continuation {
		return ""
	}
	var activity contract.Activity
	for _, m := range in.View.Messages[min(max(in.Auto.ObservationStart, 0), len(in.View.Messages)):] {
		for _, p := range m.Parts {
			if p.Kind != protocol.KindToolUse {
				continue
			}
			switch contract.Activity(p.Act) {
			case contract.ActivityCode:
				return contract.ActivityCode
			case contract.ActivityDocs:
				activity = contract.ActivityDocs
			case contract.ActivityOps:
				if activity == "" {
					activity = contract.ActivityOps
				}
			}
		}
	}
	return activity
}

func newAuto(in Input, pinned bool) autoPolicy {
	a := autoPolicy{table: startDecision(in, pinned, contract.RolloutAuto), saved: value(in.Scope.Auto)}
	a.baseline = uint8(max(0, rank(in.Catalog.BaselineTier()))) // #nosec G115 -- rank returns -1 or an index in the four-tier array; max removes -1.
	a.advice = a.validAdvice()
	return a
}

func (a autoPolicy) pinned(p *contract.Pin) Selection {
	s := Selection{Model: contract.CatalogName(p.M), Effort: contract.Effort(p.E), Domain: contract.CatalogName(p.D), Tier: value(p.Tier)}
	if alias, ok := a.in.Catalog.AliasForGroup(s.Model); ok {
		s.Alias = alias
		if s.Domain == "" {
			_, s.Domain, _ = a.in.Catalog.ModelIdentity(alias)
		}
	}
	return s
}

func (a *autoPolicy) useTemporary(p *contract.TemporaryPin) {
	a.hasPin, a.proposedPin = true, false
	a.pinProvider = p.P
	a.current = a.pinned(&contract.Pin{M: p.M, E: p.E, D: p.D})
}

func (a *autoPolicy) incumbentRoute() {
	if pin := a.in.Scope.Pin; pin != nil {
		a.hasPin, a.proposedPin = true, pin.Proposal != nil
		a.pinProvider = pin.P
		a.current = a.pinned(pin)
		return
	}
	if r := a.vote.Route; a.point == contract.ReasonLineageReset && r != nil {
		s := a.pinned(&contract.Pin{M: r.Model, E: contract.StateEffort(r.Effort)})
		if a.gate(s) == "" {
			a.current = s
			return
		}
	}
	group, _ := a.in.Catalog.AliasDefault(a.in.RequestedModel)
	if alias, ok := a.in.Catalog.AliasForGroup(group); ok {
		a.current = a.selection(alias, a.in.Auto.DefaultEffort, "")
	}
}

func chooseAuto(in Input, pinned bool) Decision {
	a := newAuto(in, pinned)
	out := &AutoDecision{BaselineDemand: a.baseline, EscalationHoldTurns: uint64(a.p.EscalationHoldTurns)} // #nosec G115 -- Catalog policy validation bounds EscalationHoldTurns to [1, MaxInt].
	voteCap := uint64(max(a.p.UpgradeVotes, a.p.DowngradeVotes))                                           // #nosec G115 -- Catalog policy validation requires positive vote thresholds.
	d := Decision{Auto: out, Reason: a.point, Outcome: "pinned", Clock: a.vote.T, Count: uint64(len(in.View.Messages)), VoteCap: voteCap}
	tmp := a.saved.Tmp.Value
	explicit := rank(contract.Tier(stringsAfterPin(in.RequestedModel)))
	refit := a.point == contract.ReasonTmpRefit && tmp != nil
	reuse := pinned || a.point == contract.ReasonPinned || a.point == contract.ReasonConflictReused || a.point == contract.ReasonLeaseBusy
	var recorded *contract.Pending
	if reuse {
		recorded = in.Auto.Reused
	}
	if recorded != nil {
		out.Pending = recorded.A
		if recorded.PT {
			return d
		}
	}
	if in.Catalog.ActivityRouting() == contract.ActivityRoutingOn {
		a.activity = contract.Activity(value(a.saved.Act))
	}
	bounded := a.saved.Demand != nil && value(a.saved.BE)
	if !reuse && a.point != contract.ReasonReview && explicit < 0 && !refit && a.advice != nil {
		accepted := acceptAdvice(in.Catalog, a.p, a.advice)
		out.Advice = &accepted
		if accepted.Activity != "" {
			a.activity = accepted.Activity
		}
		bounded = accepted.Activity != "" && accepted.Phase == contract.PhaseExecute
	}
	if !refit && explicit < 0 && tmp == nil && a.point != contract.ReasonReview {
		out.ToolActivity = toolActivity(in)
		if out.ToolActivity != "" {
			a.activity = out.ToolActivity
			if a.activity != contract.ActivityOps {
				bounded = false
			}
		}
	}
	a.incumbentRoute()
	a.currentCap = a.capability(a.current)
	out.IncumbentCapability = a.currentCap
	d.Activity = a.activity
	if refit || reuse && tmp != nil {
		if t := tmp.Pin; t != nil {
			a.useTemporary(t)
		}
	}
	raw := a.baseline
	if a.saved.Demand != nil {
		raw = *a.saved.Demand
	}
	if a.point == contract.ReasonReview || reuse {
		if a.point == contract.ReasonReview {
			d.Outcome = "review"
		}
		recovery := a.fail.Esc != nil && d.Clock <= a.fail.Hold
		tier := value(value(in.Scope.Pin).Tier)
		if tmp != nil {
			tier = tmp.Tier
		}
		selected, provider := a.current, a.pinProvider
		if recorded != nil {
			selected = a.pinned(&contract.Pin{M: recorded.M, E: recorded.E, D: recorded.D, Tier: recorded.Tier})
			provider = recorded.P
		}
		gate := a.autoGate(selected, recovery)
		if a.providerRemapped(selected, provider) {
			gate = contract.ReasonGateRejected
		}
		if (a.hasPin || recorded != nil) && gate == "" {
			if recorded == nil {
				return a.serve(d, selected, tier)
			}
			a.current, a.hasPin = selected, true
			d.Selected = &selected
			if fb := recorded.FB; fb != nil {
				s := a.pinned(&contract.Pin{M: fb.M, E: fb.E, Tier: fb.Tier})
				for _, configured := range in.Catalog.Fallbacks(a.current.Alias) {
					if configured.Model == s.Alias && s.Effort == a.current.Effort && a.gate(s) == "" {
						d.Fallback = &s
						break
					}
				}
			}
			return d
		}
		if a.point != contract.ReasonReview && (recorded != nil || a.hasPin && tmp == nil) {
			// Reselect without advancing the clock or accepting new demand.
			level := requirement(float64(raw), a.mode)
			candidates := a.candidates(recovery, tmp == nil)
			pinGate := a.pinGate(recovery)
			c := targetOf(candidates, level, false, false, !a.hasPin || pinGate != "", nil)
			if c == nil {
				if gate == contract.ReasonHold || targetOf(candidates, level, false, true, !a.hasPin || pinGate == contract.ReasonGateRejected, nil) != nil {
					a.reason(&d, contract.ReasonHold)
				}
				return a.noTarget(d, candidates, level)
			}
			if gate == contract.ReasonHold {
				a.reason(&d, contract.ReasonHold)
				d.Outcome = "model-held"
			}
			a.reportSelectionCost(&d, c.cost)
			if !c.incumbent && c.cost.Move.overCap(a.p.CashCapUSD) {
				d.Outcome = "cash-gate"
				return a.serve(d, a.current, tier)
			}
			return a.serve(d, c.route, tiers()[raw])
		}
		if gate == contract.ReasonHold {
			a.reason(&d, contract.ReasonHold)
		}
		return d
	}
	routed := float64(a.baseline)
	if a.saved.RoutedDemand != nil {
		routed = *a.saved.RoutedDemand
	} else if out.IncumbentCapability != nil {
		routed = *out.IncumbentCapability
	}
	headroom := value(a.saved.Headroom)
	if explicit >= 0 || refit {
		tier, kw, discount := explicit, "", 0.0
		if refit {
			tier, kw, discount = rank(tmp.Tier), value(tmp.KW), tmp.Discount
			out.Pending = &contract.AutoPending{Tmp: &tmp.N}
		} else {
			out.Temporary = &contract.AutoTemporary{Tier: tiers()[tier]}
			d.Reason = contract.ReasonPinModel
		}
		return a.override(d, tier, kw, discount)
	}
	var keyword *protocol.KeywordStrip
	if !a.openLoop {
		keyword = detectKeyword(in.View)
	}
	advance := a.advance(d, raw, headroom)
	if keyword != nil {
		kw := strings.ToLower(keyword.Keyword)
		tier := int(advance.raw)
		discount := advance.discount(bounded, a.saved.EP.Value != nil)
		switch kw {
		case "maxthink":
			tier, discount = 3, 0
		case "nothink":
			tier, discount = 0, 0
		case "highthink":
			tier = min(3, tier+1)
		case "lowthink":
			tier = max(0, tier-1)
		}
		out.Temporary = &contract.AutoTemporary{Tier: tiers()[tier], KW: &kw, Discount: discount}
		d.Keyword, d.Reason = keyword, contract.ReasonKeyword
		return a.override(d, tier, kw, discount)
	}
	d.Clock, d.CanVote, d.VoteCap, d.Vote, d.Escalation = advance.clock, advance.canVote, advance.cap, advance.vote, advance.escalation
	if d.Escalation != nil {
		a.reason(&d, contract.ReasonEscalation)
	}
	out.Demand, out.DemandOutcome = advance.raw, advance.outcome
	if a.advice == nil && d.Escalation == nil {
		d.Outcome = "no-advice"
		a.reason(&d, contract.ReasonClassifierUnavailable)
		if !a.hasMatchingPin() {
			return d
		}
		tier := value(value(in.Scope.Pin).Tier)
		switch a.gate(a.current) {
		case "":
			if a.point == contract.ReasonNewAsk || a.point == contract.ReasonLineageReset {
				// Retaining an eligible pin is a new selection, not a demand acceptance.
				cat := a.fingerprint()
				var cause *contract.ChangeCause
				if float64(advance.raw)-advance.discount(bounded, a.saved.EP.Value != nil) == routed {
					cause = a.changeCause(cat)
				}
				out.Pending = &contract.AutoPending{Change: &contract.AutoPendingChange{
					Mode: a.mode, Cat: a.proposalCatalog(cat), CC: cause,
				}}
			}
			return a.serve(d, a.current, tier)
		case contract.ReasonHold:
			a.reason(&d, contract.ReasonHold)
			if i := rank(tier); i >= 0 {
				advance.raw = uint8(i) // #nosec G115 -- rank returns an index in the four-tier array after the nonnegative check.
			}
			d = a.automatic(d, advance, routed, false)
			a.reason(&d, contract.ReasonHold)
			return d
		default:
			return d
		}
	}
	return a.automatic(d, advance, routed, bounded)
}

func (a autoPolicy) serve(d Decision, s Selection, tier contract.Tier) Decision {
	s.Tier = tier
	d.Selected = &s
	d.Fallback = a.fallback(s)
	return d
}

// Phase selects the capability column, not a second durable task goal.
func acceptAdvice(c *catalog.Catalog, p catalog.PolicyConfig, advice *contract.ClassifierRating) AutoAdvice {
	if advice == nil {
		return AutoAdvice{}
	}
	var phase contract.PhaseChoice
	if answer := advice.Phase.Value; answer != nil && answer.Choice != contract.PhaseUncertain && float64(answer.P) >= p.ActivityMass {
		phase = answer.Choice
	}
	var act contract.Activity
	if c.ActivityRouting() == contract.ActivityRoutingOn && advice.Act.IsColumn() && float64(advice.Conf) >= p.ActivityMass {
		act = advice.Act
		switch {
		case phase == contract.PhaseVerify || phase == contract.PhaseExecute:
			act = contract.ActivityOps
		case act == contract.ActivityOps && phase == contract.PhaseReason:
			act = contract.ActivityDebug
		case act == contract.ActivityOps && phase == contract.PhaseProduce:
			act = contract.ActivityCode
		}
	}
	return AutoAdvice{Activity: act, Phase: phase}
}
