package flow

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

// Leave 5 ms for final record enqueue and the server's reply encoding. Reserve
// one store timeout separately when waiting on a classifier or settlement.
const replyMargin = 5 * time.Millisecond

func (f *Flow) Route(parent context.Context, req contract.RouteRequest) (contract.RouteReply, error) {
	ctx, cancel := context.WithTimeout(parent, max(0, f.opts.Budget-replyMargin))
	defer cancel()
	var staged bool
	var effortMessages []contract.EffortMessage
	defer func() {
		if staged && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			f.lateReplyStaged.Add(1)
		}
	}()
	if err := ctx.Err(); err != nil {
		return contract.RouteReply{}, unavailable(err)
	}
	if err := req.Validate(); err != nil {
		return contract.RouteReply{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	if f.deps.Timing != nil {
		f.deps.Timing("route_arrival", req.AttemptID, f.deps.Now())
	}
	i := req.Identity
	if !contract.ValidTenant(i.Tenant) || len(i.Group) > 256 || strings.ContainsRune(i.Group, 31) || strings.ContainsRune(i.Principal, 31) || strings.ContainsRune(value(i.Session), 31) || strings.ContainsRune(i.Child, 31) {
		return contract.RouteReply{}, ErrInvalidRequest
	}
	c, ok := f.deps.Catalogs.Get(i.Tenant)
	if !ok {
		return contract.RouteReply{}, ErrUnavailable
	}
	group, ok := c.AliasDefault(req.RequestedModel)
	if !ok {
		return contract.RouteReply{}, ErrInvalidRequest
	}
	decisionID, err := f.deps.NewID()
	if err != nil {
		return contract.RouteReply{}, unavailable(err)
	}
	claims := receipt.Claims{Tenant: i.Tenant, AttemptID: strings.ToLower(req.AttemptID), DecisionID: decisionID}
	rollout := c.Rollout()
	if rollout.State == contract.RolloutOff {
		return f.reply(claims, policy.Decision{Reason: contract.ReasonNoScope}, protocol.TurnView{}, state.Record{}, c, nil)
	}
	view, err := protocol.View(req.Request)
	if err != nil {
		return contract.RouteReply{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	prefixes := c.Turn().HarnessPrefixes
	point := turn.Classify(view, prefixes)
	// AD-79: the projection has no verified checkpoint evidence for same-task downgrades.
	in := policy.Input{Catalog: c, View: view, Turn: point, RequestedModel: req.RequestedModel, AllowedModels: req.AllowedModels, Cost: f.deps.Cost, DeniedPairs: f.deps.DeniedPairs}
	if len(view.EffortBetaModels) != 0 {
		in.ReplayEffort = replayEffort
	}
	explicit, keyword := policy.TableOverride(in)
	cls := c.Classifier()
	hash, scoped := state.ScopeHash(i.Tenant, i.Group, i.Principal, value(i.Session), i.Child)
	claims.ScopeHash = hash
	explicitEffort := view.ExplicitRequestEffort()
	def := defaultRoute(c, string(group), explicitEffort)
	if rollout.Engine == contract.RolloutAuto {
		// Auto initialization needs actual effort evidence, not the neutral default.
		in.Auto.DefaultEffort = explicitEffort
	}
	var call *records.ClassifierCall
	var d policy.Decision
	served := def
	var recordPoint records.Point
	if !scoped {
		in.Point = contract.ReasonNoScope
		recordPoint = records.PointNewAsk
		if point != turn.NewAsk {
			// No scope means no evidence of the tool loop's source domain.
			recordPoint = records.PointContinuation
			d.Reason = contract.ReasonNoScope
		} else {
			_, alias, _ := modelForGroup(c, string(group))
			in.AllowedModels = allowedWithAliasHistory(c, in.AllowedModels, alias)
			if f.deps.Store != nil {
				if err := f.loadHolds(ctx, i.Tenant, &in); err != nil {
					f.statelessStoreErrors.Add(1)
				}
			}
			if !explicit {
				req := ratingRequest(view, c, cls, prefixes)
				result, _ := f.startRating(ctx, claims, cls, req, contract.ReasonNoScope, false, 0)
				if result != nil {
					rate, _ := f.awaitRating(ctx, cls, result, 0)
					in.Advice, call = rate.advice, rate.call
				}
			}
			in.Now = f.deps.Now()
			d, err = policy.ChooseRoute(in)
		}
	} else {
		if f.deps.Store == nil {
			return contract.RouteReply{}, ErrUnavailable
		}
		d, served, recordPoint, call, err = f.scoped(ctx, &claims, i.Child, &in, def, cls, prefixes, explicit, keyword, &staged, &effortMessages)
	}
	if err != nil {
		return contract.RouteReply{}, unavailable(err)
	}
	if err = ctx.Err(); err != nil {
		return contract.RouteReply{}, unavailable(err)
	}
	if !scoped && d.Selected != nil && rollout.State != contract.RolloutShadow {
		served = *d.Selected
	}
	proposal := d.Selected
	if value(in.Scope.Lin).Recover && value(proposal).Effort == "" {
		// A saved route without a proven effort is not a new engine proposal.
		proposal = nil
	}
	var prior *contract.Rate
	if in.Point == contract.ReasonLateRating && !explicit {
		prior = in.Scope.Rate
	}
	if rollout.State == contract.RolloutShadow {
		if d.Reason != contract.ReasonShadow {
			d.Secondary = append(d.Secondary, d.Reason)
		}
		d.Selected, d.Fallback, d.Keyword, d.Reason = nil, nil, nil, contract.ReasonShadow
	}
	// The scoped path prebuilds and validates operations before committing.
	rep, err := f.reply(claims, d, view, in.Scope, c, effortMessages)
	if err != nil {
		return contract.RouteReply{}, err
	}
	f.recordDecision(claims, req.CallID, rollout, recordPoint, d, proposal, served, call, in.Advice, prior)
	return rep, nil
}

func defaultRoute(c *catalog.Catalog, group string, effort contract.Effort) policy.Selection {
	alias, m, _ := modelForGroup(c, group)
	if effort == "" {
		effort = contract.EffortNone
	}
	return policy.Selection{Alias: alias, Model: m.GatewayModel, Domain: m.Domain, Effort: effort}
}

func modelForGroup(c *catalog.Catalog, group string) (contract.CatalogName, catalog.Model, bool) {
	alias, ok := c.AliasForGroup(contract.CatalogName(group))
	if !ok {
		return "", catalog.Model{}, false
	}
	m, _ := c.Model(alias)
	return alias, m, true
}

func pendingPassthrough(c *catalog.Catalog, def policy.Selection) contract.Pending {
	p := pendingFor(c, def, nil)
	p.PT = true
	return p
}

func pendingFor(c *catalog.Catalog, s policy.Selection, fallback *policy.Selection) contract.Pending {
	m, _ := c.Model(s.Alias)
	p := contract.Pending{M: string(s.Model), E: contract.StateEffort(s.Effort), D: string(s.Domain), P: string(m.Provider), Own: new(m.RequiresOwnHistory)}
	if s.Tier.IsRated() {
		p.Tier = new(s.Tier)
	}
	if fallback != nil {
		m, _ := c.Model(fallback.Alias)
		p.FB = &contract.PendingFallback{M: string(fallback.Model), P: string(m.Provider), Own: new(m.RequiresOwnHistory)}
		if s.Effort != "" {
			p.FB.E = contract.StateEffort(fallback.Effort)
			if fallback.Tier.IsRated() {
				p.FB.Tier = new(fallback.Tier)
			}
		}
	}
	return p
}

type effortMaps struct{ c *catalog.Catalog }

func (e effortMaps) EffortsOf(alias string) (map[string]json.RawMessage, bool) {
	m, ok := e.c.Model(contract.CatalogName(alias))
	if !ok {
		return nil, false
	}
	out := make(map[string]json.RawMessage, len(m.Efforts))
	for effort, values := range m.Efforts {
		b, err := json.Marshal(values)
		if err != nil {
			return nil, false
		}
		out[string(effort)] = b
	}
	return out, true
}

func (f *Flow) reply(claims receipt.Claims, d policy.Decision, v protocol.TurnView, scope state.Record, c *catalog.Catalog, effortMessages []contract.EffortMessage) (contract.RouteReply, error) {
	token, err := f.deps.Receipt.Sign(claims)
	if err != nil {
		return contract.RouteReply{}, unavailable(err)
	}
	r := contract.RouteReply{DecisionID: claims.DecisionID, Receipt: token, Reason: d.Reason, Fallbacks: []contract.Fallback{}}
	op := protocol.Decision{StripKeyword: d.Keyword}
	if s := d.Selected; s != nil {
		r.Model = new(string(s.Model))
		op.Model, op.Effort = new(string(s.Alias)), string(s.Effort)

		if d.Fallback != nil {
			r.Fallbacks = append(r.Fallbacks, contract.Fallback{Model: string(d.Fallback.Model)})
		}
	}
	if !stateless(claims) {
		lin := value(scope.Lin)
		op.ThinkingOff = lin.Recover
		if lin.Recover || value(lin.Origin).Unknown {
			op.StripThinking = v.ThinkingOrdinals()
		} else if d.Selected != nil {
			op.StripThinking = foreignThinking(v, scope, d.Selected.Domain)
		}
	}
	r.Patch, r.History, err = protocol.Ops(v, op, effortMaps{c})
	if err != nil {
		return contract.RouteReply{}, unavailable(err)
	}
	if len(effortMessages) > 0 {
		r.EffortMessages = effortMessages
		r.Patch = slices.DeleteFunc(r.Patch, func(p contract.Patch) bool { return p.Path == contract.PathOutputConfigEffort })
	}
	return r, nil
}

// Check every candidate in a gateway group, including candidates behind
// configured fallback groups. The adapter does not pick the deployment.
func allowedWithAliasHistory(c *catalog.Catalog, allowed []string, source catalog.Model) []string {
	if source.Domain == "" {
		return nil
	}
	order := c.CandidateOrder()
	ownHistory := make(map[contract.CatalogName]bool)
	for _, alias := range order {
		m, _ := c.Model(alias)
		if m.RequiresOwnHistory {
			ownHistory[m.GatewayModel] = true
		}
	}
	// Catalog fallback chains are one hop; aliases for the same fallback
	// group can have different ownership requirements.
	routeOwnHistory := make(map[contract.CatalogName]bool)
	for _, alias := range order {
		m, _ := c.Model(alias)
		for _, fb := range c.Fallbacks(alias) {
			target, _ := c.Model(fb.Model)
			if ownHistory[target.GatewayModel] {
				routeOwnHistory[m.GatewayModel] = true
			}
		}
	}
	source.RequiresOwnHistory = ownHistory[source.GatewayModel] || routeOwnHistory[source.GatewayModel]
	incompatible := make(map[string]bool)
	for _, alias := range order {
		m, _ := c.Model(alias)
		m.RequiresOwnHistory = ownHistory[m.GatewayModel] || routeOwnHistory[m.GatewayModel]
		if !policy.HistoryCompatible(source, m) {
			incompatible[string(m.GatewayModel)] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(allowed), func(group string) bool { return incompatible[group] })
}

func foreignThinking(v protocol.TurnView, scope state.Record, domain contract.CatalogName) []int {
	var strip []int
	for _, ordinal := range v.ThinkingOrdinals() {
		fingerprint := protocol.Fingerprint(v.Messages[ordinal])
		index := uint64(ordinal) // #nosec G115 -- The preceding slice access succeeded, so ordinal is nonnegative.
		keep := scope.Run != nil && scope.Run.D == string(domain) && index >= scope.Run.O
		for _, prov := range slices.Backward(scope.Prov) {
			if prov.Ordinal == index && prov.Fingerprint == fingerprint {
				keep = prov.Domain == string(domain)
				break
			}
		}
		if !keep {
			strip = append(strip, ordinal)
		}
	}
	return strip
}

func (f *Flow) recordDecision(claims receipt.Claims, callID *string, rollout contract.Rollout, point records.Point, d policy.Decision, proposal *policy.Selection, served policy.Selection, call *records.ClassifierCall, advice *contract.ClassifierRating, prior *contract.Rate) {
	route := func(s *policy.Selection) *records.Route {
		if s == nil {
			return nil
		}
		return &records.Route{Alias: records.Alias(s.Alias), Effort: contract.StateEffort(s.Effort)}
	}
	row := records.Decision{Tenant: records.Tenant(claims.Tenant), ScopeHash: records.ScopeHash(hex.EncodeToString(claims.ScopeHash[:])), DecisionID: records.DecisionID(claims.DecisionID), AttemptID: records.AttemptID(claims.AttemptID), Point: point, Engine: rollout.Engine, Rollout: rollout.State, Selected: route(&served), PT: d.Selected == nil, PrimaryReason: d.Reason, Classifier: call, SecondaryReasons: map[contract.Reason]uint32{}}
	if rollout.Engine == contract.RolloutAuto {
		row.Auto = route(proposal)
	} else {
		row.Table = route(proposal)
	}
	if callID != nil {
		row.CallID = new(records.CallID(*callID))
	}
	if advice != nil {
		row.Rating = &records.Rating{Tier: advice.Tier, Conf: advice.Conf, Act: advice.Act, P: advice.P, Continuation: advice.Continuation.Value, Phase: advice.Phase.Value}
	} else if prior != nil {
		row.Rating = &records.Rating{Tier: prior.Tier, Conf: prior.Conf, Act: prior.Act, P: prior.P, Continuation: prior.Cont, Phase: prior.Phase}
	}
	for _, reason := range d.Secondary {
		row.SecondaryReasons[reason]++
		f.countSecondary(string(reason))
	}
	if d.Estimated {
		f.countSecondary("estimated")
	}
	if d.Estimate != nil {
		e := d.Estimate.Cost
		row.Cost = records.CostArms{StayUSD: e.Stay.HorizonUSD, MoveUSD: e.Move.HorizonUSD, Unknown: !e.Known, Estimated: e.Move.Estimated || e.Stay.Estimated}
	}
	if d.Reason == contract.ReasonCostUnknown || row.SecondaryReasons[contract.ReasonCostUnknown] > 0 {
		f.costUnknown.Add(1)
	}
	if f.deps.Records != nil {
		f.enqueue(records.NewDecision(row, f.deps.Now))
	}
}

func (f *Flow) countSecondary(cause string) {
	n, ok := f.secondary.Load(cause)
	if !ok {
		n, _ = f.secondary.LoadOrStore(cause, new(atomic.Uint64))
	}
	n.(*atomic.Uint64).Add(1)
}
