// Package policy selects routes without reading clocks, catalogs on disk, or state stores.
// Table outcomes map to wire reasons as follows:
//
//   - pinned (explicit): pin_model; pinned (continuation): pinned or the supplied point
//   - no-advice: classifier_unavailable; escalation and escalation-unconsumed: escalation
//   - review: review
//   - model-held: hold; gate-rejected: gate_rejected
//   - keyword names: keyword
//   - same-tier, uncertain, jump, upgrade, downgrade, upgrade-pending,
//     downgrade-pending, downgrade-held, hold, cash-gate, activity-up,
//     activity-down, activity-pending, in-loop-pending, margin-gate:
//     the supplied decision point
//
// A cost_unknown cause takes precedence over an ordinary decision point. The
// escalation clock's hold is not a model/account hold and does not use reason hold.
package policy

import (
	"errors"
	"math"
	"slices"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

var ErrUnsupported = errors.New("unsupported routing engine")

// Input contains the snapshot after begin and any evidence from the request.
// Input is for Anthropic Messages. Flow owns protocol admission and rollout.
// Point is begin's reason (new_ask, lineage_reset, review, late_rating,
// escalation, or a pinned-path reason); an empty point defaults from Turn.
type Input struct {
	Catalog                  *catalog.Catalog `json:"-"`
	Scope                    contract.ScopeSnapshot
	Advice                   *contract.ClassifierRating
	View                     protocol.TurnView
	Turn                     turn.Point
	Point                    contract.Reason
	RequestedModel           string
	AllowedModels            []string      // gateway model groups
	Mode                     contract.Mode // Mode alias overrides this; empty falls back to catalog mode.
	Now                      time.Time
	Failure                  *turn.Failure
	CompletedSince           bool // a checkpoint after Scope.Vote.From
	Progress                 bool
	HeldModels, HeldAccounts map[string]time.Time // model aliases or gateway groups; expiry is exclusive
	DeniedPairs              []ProviderPair
	InputTokens              *int                            // nil: estimate from the projection; see EstimatedInputTokens
	Deployments              map[contract.CatalogName]string // resolved deployment per alias, if known
	// ReplayEffort returns the effective effort for a D66 replay, or empty for a legacy request.
	ReplayEffort func(Input, Decision) contract.Effort `json:"-"`
	Cost         CostFunc                              `json:"-"` // nil uses GatewayCost
	TableRetry   *contract.Pending                     // Recorded route for an exact-lineage Table retry.
	Auto         AutoInput
}

type ProviderPair struct{ From, To contract.CatalogName }

type Selection struct {
	Alias  contract.CatalogName
	Model  contract.CatalogName // gateway model group
	Effort contract.Effort
	Domain contract.CatalogName
	Tier   contract.Tier // empty when the pair has no table cell
}

type Escalation struct {
	Failure  contract.FailureSeen
	Consumed bool
	Hold     uint64
}

type Decision struct {
	Selected              *Selection // nil: alias passthrough
	Fallback              *Selection
	Reason                contract.Reason
	Outcome               string
	Secondary             []contract.Reason
	Estimated             bool // Either arm can be estimated independently of the other.
	Activity              contract.Activity
	Keyword               *protocol.KeywordStrip
	Estimate              *Estimate
	Vote                  *contract.VoteAdd
	VoteCap, Clock, Count uint64
	CanVote               bool // originating point may stage a late vote
	SuppressPolicy        bool
	Escalation            *Escalation
	Auto                  *AutoDecision
	AutoRecovery          bool // Recovery-only candidates were admitted for this decision.
}

type Estimate struct {
	Cost                    CostEstimate
	TaxUSD, Threshold, Mass float64
	Streak                  int
}

type table struct {
	in                            Input
	mode                          contract.Mode
	p                             catalog.PolicyConfig
	point                         contract.Reason
	activity                      contract.Activity
	activityMass                  float64
	vote                          contract.Vote
	fail                          contract.Failure
	current                       Selection
	pinProvider                   string
	incumbent                     int
	hasPin, downAllowed, openLoop bool
	proposedPin                   bool
	phaseHorizon                  uint32
}

const tierCount = 4

func tiers() [tierCount]contract.Tier {
	return [tierCount]contract.Tier{contract.TierMicro, contract.TierLow, contract.TierMedium, contract.TierHigh}
}
func rank(t contract.Tier) int { a := tiers(); return slices.Index(a[:], t) }
func value[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}

// ChooseRoute handles Table decision points, including review launch, late
// review consumption, and escalation. Engine selection is separate from rollout.
func ChooseRoute(in Input) (Decision, error) { return choose(in, false) }

// ContinueRoute rechecks a pinned route. It does not vote or tick; use
// ChooseRoute for escalation or a late answer, even inside an open loop.
func ContinueRoute(in Input) (Decision, error) { return choose(in, true) }

func choose(in Input, pinned bool) (Decision, error) {
	if in.Catalog == nil || !in.Catalog.Rollout().Engine.IsValid() {
		return Decision{}, ErrUnsupported
	}
	if in.Cost == nil {
		in.Cost = GatewayCost
	}
	if in.Catalog.Rollout().Engine == contract.RolloutAuto {
		return chooseAuto(in, pinned), nil
	}
	t := startDecision(in, pinned, contract.RolloutTable)
	advice := t.validAdvice()
	column := advice
	if r := in.Scope.Rate; column == nil && r != nil {
		// A continuation reverse-maps the settled pair in the last accepted
		// column. The stored activity is raw; keep its phase for this lookup,
		// but do not use the stored answer as a new vote.
		column = &contract.ClassifierRating{Act: r.Act, Conf: r.Conf}
		if r.Phase != nil && r.MatchesSnapshot(uint64(len(in.View.Messages))) {
			column.Phase = contract.Nullable[contract.Phase]{Present: true, Value: r.Phase}
		}
	}
	t.activity = acceptAdvice(in.Catalog, t.p, column).Activity
	if t.activity != "" {
		t.activityMass = float64(column.Conf)
	}
	explicit := rank(contract.Tier(stringsAfterPin(in.RequestedModel)))
	if explicit >= 0 {
		t.activity = ""
	}
	t.incumbent = max(0, rank(in.Catalog.BaselineTier()))
	t.current = t.route(t.incumbent)
	if pin := in.Scope.Pin; pin != nil {
		t.hasPin = true
		t.pinProvider = pin.P
		t.current = t.pinned(pin)
		if n := rank(t.current.Tier); n >= 0 {
			t.incumbent = n
		}
	}
	voteCap := uint64(max(t.p.UpgradeVotes, t.p.DowngradeVotes)) // #nosec G115 -- Catalog policy validation requires positive vote thresholds.
	d := Decision{Reason: t.point, Outcome: "pinned", Activity: t.activity, Clock: t.vote.T, Count: uint64(len(in.View.Messages)), VoteCap: voteCap}

	if pinned || t.point == contract.ReasonPinned || t.point == contract.ReasonLeaseBusy || t.point == contract.ReasonConflictReused {
		if !t.hasPin {
			return d, nil
		}
		return t.finish(d, t.current), nil
	}
	if t.point == contract.ReasonReview {
		d.Outcome = "review"
		if !t.hasMatchingPin() || t.gate(t.current) != "" {
			return d, nil
		}
		return t.finish(d, t.current), nil
	}
	n := value(in.Scope.N)
	switch t.point {
	case contract.ReasonNewAsk, contract.ReasonLineageReset:
		d.Clock++
	case contract.ReasonLateRating:
		if r := in.Scope.Rate; r != nil {
			n, d.VoteCap = r.N, r.K
			if r.T != nil {
				d.Clock = *r.T
			} else {
				d.Clock++
			}
		}
	}
	if explicit >= 0 {
		d.Reason, d.Outcome, d.SuppressPolicy = contract.ReasonPinModel, "pinned", true
		return t.finish(d, t.route(explicit)), nil
	}
	keyword := detectKeyword(in.View)
	if t.openLoop {
		keyword = nil
	}
	held := t.fail.Held(d.Clock)
	if f := in.Failure; f != nil && f.Signature != "" && f.Signature != value(t.fail.Esc) && (t.point == contract.ReasonNewAsk || t.point == contract.ReasonLineageReset || t.fail.Seen == nil || t.fail.Seen.Signature != f.Signature) && t.point != contract.ReasonLateRating {
		d.Escalation = &Escalation{Failure: contract.FailureSeen{Signature: f.Signature}}
		if t.hasPin && !t.current.Tier.IsRated() {
			if keyword != nil {
				return t.overrideAndFinish(d, t.route(t.incumbent), keyword), nil
			}
			d.Outcome, d.Reason = "gate-rejected", contract.ReasonGateRejected
			return d, nil
		}
		for i := t.incumbent + 1; t.hasPin && i < tierCount; i++ {
			target := t.route(i)
			effective := target
			if effort := t.replayEffort(target, false, false); effort != "" {
				effective.Effort = effort
			}
			if samePair(effective, t.current) {
				continue
			}
			d.Escalation.Consumed = true
			if t.point == contract.ReasonEscalation {
				d.Clock++
			}
			d.Escalation.Hold = d.Clock + uint64(t.p.EscalationHoldTurns) // #nosec G115 -- Catalog policy validation bounds EscalationHoldTurns to [1, MaxInt].
			d.Outcome, d.Reason = "escalation", contract.ReasonEscalation
			target = t.move(&d, target, false, false, 1, nil, false)
			return t.overrideAndFinish(d, target, keyword), nil
		}
	}
	if t.point == contract.ReasonEscalation {
		d.Outcome = "escalation-unconsumed"
		if !t.hasPin {
			return d, nil
		}
		return t.finish(d, t.current), nil
	}
	if advice == nil && keyword == nil {
		d.Outcome = "no-advice"
		t.reason(&d, contract.ReasonClassifierUnavailable)
		d.CanVote = t.point != contract.ReasonNoScope && !held
		switch {
		case !t.hasPin:
			return d, nil
		case !t.compatible(t.current):
			return d, nil
		default:
			return t.finish(d, t.current), nil
		}
	}
	d.CanVote = t.point != contract.ReasonNoScope && !held && !(t.point == contract.ReasonLateRating && in.Scope.Rate != nil && in.Scope.Rate.T != nil)
	votes := t.vote.L
	if t.point == contract.ReasonNoScope && advice != nil && advice.Tier.IsRated() {
		// Stateless rating still uses a fresh-history vote; there is no
		// staged write and no decision clock to advance.
		votes = []contract.VoteEntry{{Tier: advice.Tier, N: 1, K: d.VoteCap}}
	}
	if d.CanVote && advice != nil && advice.Tier.IsRated() && d.VoteCap > 0 && n > t.vote.ResetN {
		d.Vote = &contract.VoteAdd{N: n, Add: advice.Tier, K: d.VoteCap}
		votes, _ = contract.FoldVote(votes, *d.Vote)
	}
	target := t.current
	switch {
	case held:
		d.Outcome = "hold"
	case advice == nil:
		d.Outcome = "no-advice"
	case !advice.Tier.IsRated():
		d.Outcome = "uncertain"
	case rank(advice.Tier) == t.incumbent:
		d.Outcome = "same-tier"
	default:
		target = t.voteMove(&d, *advice, votes)
	}
	if advice != nil && samePair(target, t.current) && (d.Outcome == "same-tier" || d.Outcome == "uncertain" || d.Outcome == "hold" || d.Outcome == "upgrade-pending" || d.Outcome == "downgrade-pending" || d.Outcome == "downgrade-held") {
		if next := t.route(t.incumbent); !samePair(next, t.current) {
			target = t.lateral(&d, next, held, t.sameTask(advice), votes)
		}
	}
	return t.overrideAndFinish(d, target, keyword), nil
}

func (t table) sameTask(a *contract.ClassifierRating) bool {
	return t.openLoop || t.in.Progress || a != nil && float64(value(a.Continuation.Value)) >= t.p.ContinuationMass
}
func streak(v []contract.VoteEntry, n int, up bool) int {
	count := 0
	for i := len(v) - 1; i >= 0; i-- {
		if (rank(v[i].Tier) > n) != up {
			break
		}
		count++
	}
	return count
}
func mass(a contract.ClassifierRating, n int, up bool) float64 {
	var sum float64
	for i, p := range [...]contract.Probability{a.P.Micro, a.P.Low, a.P.Medium, a.P.High} {
		if (i > n) == up {
			sum += float64(p)
		}
	}
	return sum
}
func bar(base, slope, pivot, tax float64, known bool) float64 {
	if !known {
		return base + slope
	}
	if math.IsInf(tax+pivot, 1) {
		if tax > pivot {
			return base + slope/(1+pivot/tax)
		}
		ratio := tax / pivot
		return base + slope*(ratio/(1+ratio))
	}
	return base + slope*(tax/(tax+pivot))
}
func (t table) voteMove(d *Decision, a contract.ClassifierRating, votes []contract.VoteEntry) Selection {
	i := rank(a.Tier)
	up := i > t.incumbent
	need := t.p.DowngradeVotes
	if up {
		need = t.p.UpgradeVotes
	}
	if t.vote.M == 0 {
		need = 1
	}
	if up {
		next := t.route(i)
		support := mass(a, t.incumbent, true)
		s := streak(votes, t.incumbent, true)
		c := t.cost(next)
		tax := c.SwitchTaxUSD
		threshold := bar(t.p.UpgradeBase, t.p.UpgradeSlope, t.p.UpgradePivotUSD, tax, c.Known || !t.hasPin)
		d.Estimate = &Estimate{c, tax, threshold, support, s}
		jump := i-t.incumbent >= 2 && support >= t.p.JumpConfidence
		d.Outcome = "upgrade-pending"
		if !jump && (s < need || support < threshold) {
			t.unknown(d, c)
			return t.current
		}
		d.Outcome = "upgrade"
		if jump {
			d.Outcome = "jump"
		}
		return t.move(d, next, false, jump, support, votes, true)
	}
	d.Outcome = "downgrade-pending"
	for j := i; j < t.incumbent; j++ {
		next := t.route(j)
		c := t.cost(next)
		tax := c.DowngradeTaxUSD
		support, s := mass(a, j, false), streak(votes, j, false)
		threshold := bar(t.p.DowngradeMass, t.p.DowngradeSlope, t.p.DowngradePivotUSD, tax, c.Known || !t.hasPin)
		e := &Estimate{c, tax, threshold, support, s}
		if j == i {
			d.Estimate = e
		}
		if support < threshold || s < need {
			if t.hasPin && !c.Known && s >= need && support >= t.p.DowngradeMass {
				d.note(contract.ReasonCostUnknown)
			}
			continue
		}
		d.Estimate = e
		if t.sameTask(&a) && !t.downAllowed {
			d.Outcome = "downgrade-held"
			t.unknown(d, c)
			return t.current
		}
		d.Outcome = "downgrade"
		return t.move(d, next, true, false, support, votes, true)
	}
	t.unknown(d, d.Estimate.Cost)
	return t.current
}

func (t table) lateral(d *Decision, next Selection, held, sameTask bool, votes []contract.VoteEntry) Selection {
	order := t.strength(next, t.current)
	if held && order <= 0 {
		return t.current
	}
	cheaper := order < 0 || t.cheaper(next.Alias, t.current.Alias)
	if sameTask && cheaper && !t.downAllowed {
		d.Outcome = "downgrade-held"
		return t.current
	}
	c := t.cost(next)
	support := t.activityMass
	if t.activity == "" {
		support = 1
	}
	d.Outcome = "activity-pending"
	if order < 0 {
		d.Estimate = &Estimate{Cost: c, TaxUSD: c.DowngradeTaxUSD}
		if t.hasPin && (!c.Known || c.DowngradeTaxUSD > 0) && t.vote.M != 0 {
			t.unknown(d, c)
			return t.current
		}
		d.Outcome = "activity-down"
	} else {
		threshold := bar(t.p.UpgradeBase, t.p.UpgradeSlope, t.p.UpgradePivotUSD, c.SwitchTaxUSD, c.Known || !t.hasPin)
		d.Estimate = &Estimate{Cost: c, TaxUSD: c.SwitchTaxUSD, Threshold: threshold, Mass: support}
		if support < threshold {
			t.unknown(d, c)
			return t.current
		}
		d.Outcome = "activity-up"
	}
	return t.move(d, next, cheaper, false, support, votes, false)
}

func (t table) move(d *Decision, next Selection, cheaper, jump bool, support float64, votes []contract.VoteEntry, tierVote bool) Selection {
	if t.gate(next) != "" {
		return next
	}
	if d.Estimate == nil {
		d.Estimate = &Estimate{Cost: t.cost(next)}
	}
	c := d.Estimate.Cost
	t.unknown(d, c)
	matchingPin := t.hasMatchingPin()
	if matchingPin && t.gate(t.current) == "" && !samePair(next, t.current) && c.Move.overCap(t.p.CashCapUSD) {
		d.Outcome = "cash-gate"
		return t.current
	}
	if t.openLoop && d.Escalation == nil && support < t.p.InLoopMoveBar && !samePair(next, t.current) {
		d.Outcome = "in-loop-pending"
		return t.current
	}
	from, known := t.comparisonModel()
	to, _ := t.in.Catalog.Model(next.Alias)
	if matchingPin && known && from.Provider != to.Provider {
		margin := cheaper || c.Stay.Known && c.Move.Known && c.Move.HorizonUSD < c.Stay.HorizonUSD
		stronger := t.strength(next, t.current) > 0
		if rank(next.Tier) >= t.incumbent && (stronger || !margin) {
			threshold := bar(t.p.UpgradeBase, t.p.UpgradeSlope, t.p.UpgradePivotUSD, c.SwitchTaxUSD, c.Known || !t.hasPin)
			if t.in.Advice == nil || !stronger && !tierVote || !jump && (streak(votes, t.incumbent, true) < t.requiredUpgradeVotes() || mass(*t.in.Advice, t.incumbent, true) < threshold) {
				d.Outcome = "upgrade-pending"
				return t.current
			}
		}
		if margin {
			if !c.Stay.Known || !c.Move.Known || !(c.Stay.HorizonUSD-c.Move.HorizonUSD > float64(t.in.Catalog.Margin(t.mode))*c.Stay.HorizonUSD) {
				d.Outcome = "margin-gate"
				return t.current
			}
		}
	}
	return next
}
func (t table) requiredUpgradeVotes() int {
	if t.vote.M == 0 {
		return 1
	}
	return t.p.UpgradeVotes
}
func (t table) unknown(d *Decision, c CostEstimate) {
	d.Estimated = d.Estimated || c.Move.Estimated
	if !c.Known && t.hasPin {
		t.reason(d, contract.ReasonCostUnknown)
	} else if c.Move.PriceMissing {
		d.note(contract.ReasonCostUnknown)
	}
}
func (t table) reason(d *Decision, r contract.Reason) {
	if d.Reason == r {
		return
	}
	if preservesPoint(d.Reason, r) {
		d.note(r)
		return
	}
	if d.Reason != "" {
		d.note(d.Reason)
	}
	if i := slices.Index(d.Secondary, r); i >= 0 {
		d.Secondary = slices.Delete(d.Secondary, i, i+1)
	}
	d.Reason = r
}
func preservesPoint(point, cause contract.Reason) bool {
	if cause == contract.ReasonCostUnknown {
		switch point {
		case contract.ReasonEscalation, contract.ReasonLateRating, contract.ReasonLineageReset, contract.ReasonNoScope:
			return true
		}
	}
	return point == contract.ReasonNoScope && cause == contract.ReasonClassifierUnavailable
}
func (d *Decision) note(r contract.Reason) {
	if !slices.Contains(d.Secondary, r) {
		d.Secondary = append(d.Secondary, r)
	}
}
func samePair(a, b Selection) bool { return a.Model == b.Model && a.Effort == b.Effort }
func sign(x float64) int {
	if x < 0 {
		return -1
	}
	if x > 0 {
		return 1
	}
	return 0
}
func positive(x float64) float64 { return math.Max(0, x) }
