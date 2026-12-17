package flow

import (
	"context"
	"math"
	"reflect"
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

func (f *Flow) scoped(ctx context.Context, claims *receipt.Claims, child string, in *policy.Input, def policy.Selection, cls catalog.ClassifierConfig, prefixes []string, explicit bool, keyword *protocol.KeywordStrip, staged *bool, effortMessages *[]contract.EffortMessage) (d policy.Decision, served policy.Selection, point records.Point, call *records.ClassifierCall, err error) {
	c := in.Catalog
	ttl := c.State()
	count, hash := turn.Lineage(in.View)
	mode := c.ModeForRequest(in.RequestedModel, "")
	newAsk := in.Turn == turn.NewAsk
	shadow := c.Rollout().State == contract.RolloutShadow
	messageCount := uint64(count)                                  // #nosec G115 -- turn.Lineage returns len of the message slice.
	reviewEvery := uint64(c.TablePolicy(mode).ReviewEveryRequests) // #nosec G115 -- Catalog policy validation bounds ReviewEveryRequests to [0, MaxInt].
	begin := state.BeginInput{AttemptID: claims.AttemptID, Lineage: contract.Lineage{C: messageCount, H: hash, Turn: string(in.Turn)}, HasAssistant: in.View.HasAssistant(), PrefixHash: func(n int) (string, bool) { return turn.PrefixHash(in.View, n) }, NewAsk: newAsk, Continuation: !newAsk, Child: turn.IsSpawn(child, false), Engine: c.Rollout().Engine, Shadow: shadow, ReviewEveryRequests: reviewEvery, TablePin: explicit, TableKeyword: keyword != nil, AliasDefault: pendingPassthrough(c, def), LeaseTTL: time.Duration(cls.TimeoutMS) * time.Millisecond, PendingTTL: ttl.PendingTTL, ScopeTTL: ttl.ScopeTTL}
	auto := begin.Engine == contract.RolloutAuto
	none := in.Turn == turn.None
	if begin.Continuation {
		in.Turn = turn.Continuation
	}
	if cls.TimeoutMS == 0 {
		// An inactive tenant needs no classifier lease beyond the request.
		begin.LeaseTTL = f.opts.Budget
	}
	if failure, ok := turn.RepeatedFailure(in.View); ok {
		in.Failure = &failure
		begin.RepeatedFailure = &contract.FailureSeen{Signature: failure.Signature}
	}
	if begin.Continuation && f.opts.BoundedWait > 0 {
		var settled bool
		settled, err = f.wait(ctx, claims.ScopeHash, begin)
		if err != nil {
			return
		}
		if settled {
			begin.Continuation = false
		}
	}
	if err = f.loadHolds(ctx, claims.Tenant, in); err != nil {
		return
	}
	in.Now = f.deps.Now()
	if auto {
		begin.ReviewEveryRequests = uint64(c.Policy().ReviewEveryRequests) // #nosec G115 -- Catalog policy validation bounds ReviewEveryRequests to [0, MaxInt].
		begin.TablePin, begin.TableKeyword = false, false
		begin.Auto = autoBegin(*in, prefixes)
	}
	if c.Rollout().State != contract.RolloutShadow {
		base := *in
		begin.RunCompatible = func(run contract.DomainRun, route contract.Pending) bool {
			from := runModel(run)
			_, to, found := modelForGroup(c, route.M)
			return found && policy.OpenLoopCompatible(from, to)
		}
		begin.PinnedFallback = func(rec state.Record, pin contract.Pending, newAsk bool) *contract.PendingFallback {
			checked := base
			checked.Scope, checked.Point = rec, contract.ReasonPinned
			if newAsk {
				checked.Turn = turn.NewAsk
			}
			d, err := f.continueRoute(checked, state.BeginResult{Pending: &pin})
			if err != nil || !auto && d.Reason == contract.ReasonHold || d.Selected == nil ||
				string(d.Selected.Model) != pin.M || contract.StateEffort(d.Selected.Effort) != pin.E || string(d.Selected.Domain) != pin.D {
				return nil
			}
			return pendingFor(c, *d.Selected, d.Fallback).FB
		}
	}
	res, e := f.begin(ctx, claims.ScopeHash, begin)
	if e != nil {
		err = e
		return
	}
	claims.Sequence = res.Seq
	*staged = res.Record.Pend[claims.AttemptID].Seq == res.Seq
	in.Scope, in.Point = res.Record, res.Reason
	if auto && res.LateRating != nil {
		in.Scope.Rate = res.LateRating
	}
	if res.ProvisionalPin != nil && (!auto || value(in.Scope.Auto).Tmp.Value == nil && res.Reason != contract.ReasonPinModel) {
		in.Scope.Pin = res.ProvisionalPin
	}
	spawn := begin.Child && res.Seq == 1
	point = records.PointContinuation
	switch {
	case spawn:
		point = records.PointSpawn
	case none: // AD-72: raw None is recorded as continuation, even on a review.
	case res.Reason == contract.ReasonReview:
		point = records.PointReview
	case res.Reason == contract.ReasonEscalation:
		point = records.PointEscalation
	case res.NewAsk:
		point = records.PointNewAsk
	}
	if res.NewAsk {
		in.Turn = turn.NewAsk
	}
	if auto {
		in.Auto.ObservationStart = observationStart(*in, prefixes)
	}
	var handoff chan *policy.Decision
	var late bool
	if res.Mode == state.ModeDecide && res.AcquiredLease {
		req := ratingRequest(in.View, c, cls, prefixes)
		var result <-chan ratingResult
		result, handoff = f.startRating(ctx, *claims, cls, req, res.Reason, spawn, ttl.ScopeTTL)
		if handoff != nil {
			defer close(handoff)
			if res.Reason == contract.ReasonReview {
				late = true
			} else {
				var rate ratingResult
				rate, late = f.awaitRating(ctx, cls, result, 2)
				in.Advice, call = rate.advice, rate.call
			}
		}
	}
	routing := *in
	if res.PrevRun != nil {
		routing.Scope.Run = res.PrevRun
	}
	if res.OpeningRecovery {
		d, err = openingRepair(routing, def, res)
	} else if res.Mode == state.ModeDecide {
		d, err = policy.ChooseRoute(routing)
	} else {
		d, err = f.continueRoute(routing, res)
	}
	if res.Retry && res.NewAsk && (res.Mode == state.ModePinned || res.Reason == contract.ReasonTmpRefit) {
		d.Keyword = keyword
	}
	if err != nil {
		return
	}
	served = derefSelection(d.Selected, def)
	var anchor *contract.DomainRun
	if c.Rollout().State == contract.RolloutLive && in.Turn == turn.Continuation {
		anchor = routing.Scope.Run
		if anchor == nil && routing.Scope.Pin != nil {
			p := routing.Scope.Pin
			anchor = &contract.DomainRun{M: p.M, E: p.E, D: p.D, P: p.P, Own: p.Own, Seq: p.Seq}
		}
	}
	if !res.OpeningRecovery && d.Selected == nil && res.Mode == state.ModeDecide && !matchesOpenLoop(c, anchor, served) {
		// A review normally leaves an ineligible incumbent to the alias.
		// If that would break the run, try the continuation gate.
		alternative, routeErr := policy.ContinueRoute(routing)
		if routeErr != nil {
			err = routeErr
			return
		}
		if alternative.Selected != nil {
			d.Selected, d.Fallback = alternative.Selected, alternative.Fallback
			d.Reason, d.Secondary = alternative.Reason, alternative.Secondary
			d.Estimated, d.Estimate = alternative.Estimated, alternative.Estimate
			served = *d.Selected
		}
	}
	if err = f.guardOpenLoop(ctx, *claims, c, anchor, served, def, res, false); err != nil {
		return
	}
	if shadow && !res.OpeningRecovery {
		served = def
	}
	recovering := value(in.Scope.Lin).Recover
	if recovering {
		keepThinkingOff(&d, &served)
	}
	messages, appendEffort, effortTurn := effortPlan(routing, d, claims.AttemptID)
	*effortMessages = messages
	served = effectiveEffort(*in, d.Activity, served, messages)
	desired := pendingPassthrough(c, served)
	if (!shadow || res.OpeningRecovery) && d.Selected != nil {
		desired = pendingFor(c, served, effortFallback(*in, d.Activity, d.Fallback, messages))
	}
	desired.EffortBeta = len(messages) > 0
	// Recovery omits the Auto policy payload; a prior engine marker may survive.
	desired.AutoShadow = auto && shadow
	desired.AutoRecovery = auto && !shadow && recovering
	restage := res.Mode == state.ModeDecide || appendEffort != nil || effortTurn != in.Scope.EffortTurn || !res.Record.Pend[claims.AttemptID].SameRoute(desired)
	countDwell := res.CountDwell && !desired.PT && desired.E != ""
	if restage || countDwell {
		render := d
		if shadow {
			render = policy.Decision{Reason: contract.ReasonShadow}
		}
		if _, err = f.reply(*claims, render, in.View, in.Scope, c, messages); err != nil {
			return
		}
		commit := state.CommitInput{AttemptID: claims.AttemptID, Ver: res.Ver, Point: res.Reason, Pending: desired, EffortChange: appendEffort, EffortTurn: &effortTurn, KeepLease: late, SuppressPolicy: d.SuppressPolicy, PendingTTL: ttl.PendingTTL, ScopeTTL: ttl.ScopeTTL, Restage: res.Mode == state.ModePinned, CountDwell: countDwell, CountAsk: countDwell && res.NewAsk, DwellOnly: !restage}
		commit.KeepLeaseOnConflict = late && res.NewAsk && !res.OpeningRecovery
		commit.Pending.R, commit.Pending.V = rateRecord(in.Advice, res.Seq, res.Reason, d, in.Now), d.Vote
		deferred := d.Selected != nil && d.Selected.Effort != served.Effort && len(messages) != 0
		if auto && res.Mode == state.ModeDecide && !recovering {
			stageAuto(&commit, d.Auto, shadow, deferred)
			commit.Auto.Retry = res.Retry
			commit.Auto.AdaptiveEconomics = begin.Auto.AdaptiveEconomics
		}
		if esc := d.Escalation; esc != nil {
			commit.Escalation = &state.Escalation{Failure: esc.Failure, Consumed: esc.Consumed, Hold: esc.Hold}
		}
		storeCtx, stop := f.storeContext(ctx)
		result, e := f.deps.Store.Commit(storeCtx, claims.ScopeHash, commit)
		stop()
		if e != nil {
			err = e
			return
		}
		if result.Conflict {
			if !restage {
				err = f.retryPinnedDwell(ctx, claims.ScopeHash, res, commit)
				return // A version conflict cannot change the staged reply.
			}
			*effortMessages = nil
			opening := res.OpeningRecovery
			begin.ConflictRetry, begin.ConflictPending = true, res.Record.Pend
			begin.LateAskRetry = result.RetainedLease
			var retryStaged bool
			if result.RetainedLease {
				lateDecision := d
				defer func() {
					if err == nil && retryStaged && res.RetainedLateAsk {
						handoff <- &lateDecision
					} else {
						handoff <- nil
					}
				}()
			}
			if !opening {
				begin.NewAsk = res.NewAsk
			}
			original := res
			res, err = f.begin(ctx, claims.ScopeHash, begin)
			if err != nil {
				return
			}
			retryStaged = stagedBy(res, claims.AttemptID)
			*staged = *staged || retryStaged
			if opening {
				claims.Sequence, in.Scope, in.Point = res.Seq, res.Record, res.Reason
				in.Advice = nil
				d, served, err = f.retryOpeningRepair(ctx, *claims, *in, def, res)
				*staged = *staged || err == nil
				return
			}
			if res.Pending == nil {
				err = ErrUnavailable
				return
			}
			previous := in.Scope
			claims.Sequence, in.Scope, in.Point = res.Seq, res.Record, res.Reason
			if res.NewAsk {
				in.Turn = turn.NewAsk
				anchor = nil
			}
			if res.Record.Lin != nil && !res.Record.Lin.SameTurn(begin.Lineage) {
				// The winner selected the fallback route, not the history
				// of this request's older transcript.
				in.Scope.Run, in.Scope.Prov, in.Scope.Lin = previous.Run, previous.Prov, previous.Lin
				in.Scope.EffortChanges, in.Scope.EffortTurn = previous.EffortChanges, previous.EffortTurn
			}
			in.Advice = nil
			if shadow {
				// Route records the proposal before clearing it for the alias reply.
				d.Reason = res.Reason
				return
			}
			checked := *in
			if anchor != nil {
				checked.Scope.Run = anchor
			}
			d, err = f.continueRoute(checked, res)
			if err != nil {
				return
			}
			if res.Retry && res.NewAsk {
				d.Keyword = keyword
			}
			served = derefSelection(d.Selected, def)
			if recovering {
				keepThinkingOff(&d, &served)
			}
			_, found := c.AliasForGroup(contract.CatalogName(res.Pending.M))
			if err = f.guardOpenLoop(ctx, *claims, c, anchor, served, def, res, !res.Pending.PT && !found); err != nil {
				return
			}
			messages, appendEffort, effortTurn = effortPlan(*in, d, claims.AttemptID)
			if appendEffort != nil && (!retryStaged || res.Pending.Seq == 0) {
				messages, appendEffort, effortTurn = nil, nil, 0
			}
			*effortMessages = messages
			served = effectiveEffort(*in, d.Activity, served, messages)
			if retryStaged {
				desired := pendingPassthrough(c, def)
				if d.Selected != nil {
					desired = pendingFor(c, served, effortFallback(*in, d.Activity, d.Fallback, messages))
				}
				desired.EffortBeta = len(messages) > 0
				restage := appendEffort != nil || effortTurn != in.Scope.EffortTurn || !res.Pending.SameRoute(desired)
				countDwell := !desired.PT && desired.E != "" && retryDwell(original, res, desired)
				if restage || countDwell {
					if _, err = f.reply(*claims, d, in.View, in.Scope, c, messages); err != nil {
						return
					}
					storeCtx, stop := f.storeContext(ctx)
					result, err = f.deps.Store.Commit(storeCtx, claims.ScopeHash, state.CommitInput{
						AttemptID: claims.AttemptID, Ver: res.Ver, Pending: desired, EffortChange: appendEffort, EffortTurn: &effortTurn, Restage: true, ScopeTTL: ttl.ScopeTTL, CountDwell: countDwell, CountAsk: countDwell && res.NewAsk, DwellOnly: !restage,
					})
					stop()
					if err == nil && result.Conflict && !restage {
						return
					}
					if err == nil && result.Conflict {
						if err = f.restageUnavailable(ctx, *claims, res, pendingPassthrough(c, def), ttl.ScopeTTL); err == nil {
							err = ErrUnavailable
						}
					}
					if err == nil && res.Pending.Seq != 0 {
						in.Scope.Run = result.Run
					}
				}
			}
			return
		}
		*staged = true
		in.Scope.Run = result.Run
	}
	if late {
		handoff <- &d
	}
	return
}

func keepThinkingOff(d *policy.Decision, served *policy.Selection) {
	served.Effort, served.Tier = "", ""
	// Preserve the engine proposal for telemetry. Reply rendering removes
	// the effort ops independently of the effort the engine selected.
	d.SuppressPolicy, d.Vote, d.Escalation = true, nil, nil
}

func (f *Flow) retryOpeningRepair(ctx context.Context, claims receipt.Claims, in policy.Input, def policy.Selection, res state.BeginResult) (policy.Decision, policy.Selection, error) {
	if !res.OpeningRecovery || !res.Retry {
		return policy.Decision{}, def, ErrUnavailable
	}
	d, err := openingRepair(in, def, res)
	if err != nil {
		return d, def, err
	}
	served := derefSelection(d.Selected, def)
	keepThinkingOff(&d, &served)
	pending := pendingPassthrough(in.Catalog, served)
	if d.Selected != nil {
		pending = pendingFor(in.Catalog, served, nil)
	}
	rollout := in.Catalog.Rollout()
	pending.AutoShadow = rollout.Engine == contract.RolloutAuto && rollout.State == contract.RolloutShadow
	pending.AutoRecovery = rollout.Engine == contract.RolloutAuto && rollout.State == contract.RolloutLive
	if _, err = f.reply(claims, d, in.View, in.Scope, in.Catalog, nil); err != nil {
		return d, served, err
	}
	ttl := in.Catalog.State()
	storeCtx, stop := f.storeContext(ctx)
	defer stop()
	result, err := f.deps.Store.Commit(storeCtx, claims.ScopeHash, state.CommitInput{
		AttemptID: claims.AttemptID, Ver: res.Ver, Point: res.Reason, Pending: pending,
		SuppressPolicy: true, PendingTTL: ttl.PendingTTL, ScopeTTL: ttl.ScopeTTL,
	})
	if err == nil && result.Conflict {
		err = ErrUnavailable
	}
	return d, served, err
}

func openingRepair(in policy.Input, def policy.Selection, res state.BeginResult) (policy.Decision, error) {
	c := in.Catalog
	p := c.TablePolicy(c.ModeForRequest(in.RequestedModel, in.Mode))
	if c.Rollout().Engine == contract.RolloutAuto {
		p = c.Policy()
	}
	d := policy.Decision{Reason: res.Reason, Count: uint64(len(in.View.Messages)), Clock: value(in.Scope.Vote).T,
		VoteCap: uint64(max(p.UpgradeVotes, p.DowngradeVotes))} // #nosec G115 -- Catalog validation bounds vote caps to positive integers.
	if res.Reason == contract.ReasonNewAsk || res.Reason == contract.ReasonLineageReset {
		d.Clock++
	}
	run := res.PrevRun
	if run == nil || string(def.Model) == run.M && matchesOpenLoop(in.Catalog, run, def) {
		return d, nil
	}
	alias, m, ok := modelForGroup(c, run.M)
	s := policy.Selection{Alias: alias, Model: m.GatewayModel, Domain: m.Domain}
	in.Scope.Run = run
	if c.Rollout().State == contract.RolloutShadow || !ok || !policy.EligibleRecoveryRoute(in, s) {
		return policy.Decision{}, ErrUnavailable
	}
	d.Selected = &s
	return d, nil
}

func runModel(run contract.DomainRun) catalog.Model {
	return catalog.Model{GatewayModel: contract.CatalogName(run.M), Domain: contract.CatalogName(run.D), Provider: contract.CatalogName(run.P), RequiresOwnHistory: value(run.Own)}
}

func matchesOpenLoop(c *catalog.Catalog, run *contract.DomainRun, served policy.Selection) bool {
	if run == nil {
		return true
	}
	if string(served.Domain) != run.D {
		return false
	}
	to, ok := c.Model(served.Alias)
	if !ok || string(to.Domain) != run.D {
		return false
	}
	return policy.OpenLoopCompatible(runModel(*run), to)
}

func (f *Flow) guardOpenLoop(ctx context.Context, claims receipt.Claims, c *catalog.Catalog, anchor *contract.DomainRun, served, def policy.Selection, res state.BeginResult, unresolved bool) error {
	if anchor == nil || !unresolved && matchesOpenLoop(c, anchor, served) {
		return nil
	}
	if stagedBy(res, claims.AttemptID) {
		if err := f.restageUnavailable(ctx, claims, res, pendingPassthrough(c, def), c.State().ScopeTTL); err != nil {
			return err
		}
	}
	return ErrUnavailable
}

func stagedBy(res state.BeginResult, attempt string) bool {
	p, ok := res.Record.Pend[attempt]
	return ok && (p.Seq == res.Seq || res.RetainedLateAsk && p.Seq == 0)
}

// retryPinnedDwell tries once without another Begin or any change to the
// staged route. An outcome or exact retry can advance the version without
// changing the selection; a newer lineage, pair or dwell checkpoint cannot.
func (f *Flow) retryPinnedDwell(ctx context.Context, scope [32]byte, res state.BeginResult, commit state.CommitInput) error {
	storeCtx, stop := f.storeContext(ctx)
	rec, found, err := f.deps.Store.Read(storeCtx, scope)
	stop()
	if err != nil {
		return err
	}
	if !found || rec.Lin == nil || res.Record.Lin == nil || !rec.Lin.SameTurn(*res.Record.Lin) || rec.Lin.Recover {
		return nil
	}
	p, ok := rec.Pend[commit.AttemptID]
	original := res.Record.Pend[commit.AttemptID]
	if !ok || p.Seq != res.Seq || p.C != original.C || !p.SameRoute(commit.Pending) || !sameOrOlderConfirmation(rec.Pin, p.Seq, p) ||
		!reflect.DeepEqual(value(p.A).Tmp, value(original.A).Tmp) ||
		value(value(rec.Auto).Tmp.Value).N != value(value(res.Record.Auto).Tmp.Value).N {
		return nil
	}
	pin := value(rec.Pin)
	confirmedRetry := pin.Seq > p.Seq // The confirmation guard already checked the pair.
	if !sameDwellCheckpoint(res.Record.Vote, rec.Vote) {
		before, after := value(res.Record.Vote), value(rec.Vote)
		pair := contract.VoteRoute{Model: p.M, Effort: string(p.E)}
		if !confirmedRetry || !commit.CountAsk || before.Route != nil || before.ResetN != after.ResetN ||
			after.Dwell != 0 || after.From != p.C || value(after.Route) != pair {
			return nil
		}
		// A same-pair success can initialize the first checkpoint but cannot mark the ask.
		commit.CountDwell = false
	}
	run, staged := value(rec.Run), value(res.Record.Run)
	if confirmedRetry && pin.Seq == run.Seq && reflect.DeepEqual(run.Own, p.Own) && reflect.DeepEqual(pin.Own, p.Own) {
		run.Own = staged.Own // Success narrowed the run to the primary's ownership.
	}
	run.Seq = staged.Seq // An overlapping exact retry can stage the same run.
	if !reflect.DeepEqual(run, staged) {
		return nil
	}
	commit.Ver = value(rec.Ver)
	storeCtx, stop = f.storeContext(ctx)
	defer stop()
	_, err = f.deps.Store.Commit(storeCtx, scope, commit)
	return err // A second version conflict is not an error.
}

func sameDwellCheckpoint(before, after *contract.Vote) bool {
	a, b := value(before), value(after)
	return a.ResetN == b.ResetN && a.From == b.From && a.Dwell == b.Dwell && reflect.DeepEqual(a.Route, b.Route)
}

// A same-turn retry can confirm the original pair without counting dwell.
// Its newer sequence is harmless only if it confirmed the same route.
func sameOrOlderConfirmation(pin *contract.Pin, seq uint64, p contract.Pending) bool {
	return pin == nil || pin.Seq < seq || pin.Seq > seq && pin.Proposal == nil &&
		pin.M == p.M && pin.E == p.E && pin.D == p.D && pin.P == p.P
}

// A conflicting restage can still select on the same turn. The original
// distinct attempt must still be pending so a replacement cannot count twice.
func retryDwell(original, retry state.BeginResult, selected contract.Pending) bool {
	if !original.CountDwell || !retry.Retry || retry.PriorAttemptSeq != original.Seq ||
		value(original.Record.Vote).ResetN != value(retry.Record.Vote).ResetN {
		return false
	}
	pin := retry.Record.Pin
	if pin == nil || pin.Proposal != nil || pin.Seq < original.Seq {
		return true
	}
	return sameOrOlderConfirmation(pin, original.Seq, selected) && sameDwellCheckpoint(original.Record.Vote, retry.Record.Vote)
}

func (f *Flow) restageUnavailable(ctx context.Context, claims receipt.Claims, res state.BeginResult, pending contract.Pending, ttl time.Duration) error {
	commit := state.CommitInput{AttemptID: claims.AttemptID, Ver: res.Ver, Pending: pending, EffortTurn: new(0), Restage: true, ScopeTTL: ttl}
	restage := func() (state.CommitResult, error) {
		storeCtx, stop := f.storeContext(ctx)
		defer stop()
		return f.deps.Store.Commit(storeCtx, claims.ScopeHash, commit)
	}
	result, err := restage()
	if err != nil || !result.Conflict {
		return err
	}
	storeCtx, stop := f.storeContext(ctx)
	rec, ok, err := f.deps.Store.Read(storeCtx, claims.ScopeHash)
	stop()
	// A newer begin can already have settled and removed its pending entry.
	// Use the begin counter, not just the pending map, to fence the retry.
	p, live := rec.Pend[claims.AttemptID]
	if err != nil || !ok || !live || rec.Lin == nil || !reflect.DeepEqual(rec.Lin, res.Record.Lin) ||
		value(rec.N) != res.Seq || p.Seq != res.Record.Pend[claims.AttemptID].Seq || !reflect.DeepEqual(rec.Run, res.Record.Run) {
		return err
	}
	commit.Ver = value(rec.Ver)
	_, err = restage()
	return err
}

func (f *Flow) begin(ctx context.Context, hash [32]byte, in state.BeginInput) (state.BeginResult, error) {
	storeCtx, stop := f.storeContext(ctx)
	defer stop()
	return f.deps.Store.Begin(storeCtx, hash, in)
}

func (f *Flow) continueRoute(in policy.Input, res state.BeginResult) (policy.Decision, error) {
	p := value(res.Pending)
	if in.Catalog.Rollout().Engine == contract.RolloutAuto {
		if res.ReusedPending {
			in.Auto.Reused = res.Pending
		} else if !p.PT {
			in.Scope.Pin = p.ProvisionalPin(in.Scope.Pin)
			if a := in.Scope.Auto; a != nil && a.Tmp.Value != nil && value(p.A).Tmp == nil {
				// A stale conflict can see another lineage's override. Use
				// the automatic pin Begin chose, not the winner's tmp.pin.
				checked := *a
				checked.Tmp.Value = nil
				in.Scope.Auto = &checked
			}
		} else {
			return policy.Decision{Reason: res.Reason}, nil
		}
		return policy.ContinueRoute(in)
	}
	if p.PT {
		return policy.Decision{Reason: res.Reason}, nil
	}
	// Recheck the route begin picked, not a different settled incumbent.
	checked := in
	checked.Scope.Pin = &contract.Pin{M: p.M, E: p.E, D: p.D, P: p.P, Own: p.Own, Seq: p.Seq, Tier: p.Tier}
	if res.ReusedPending {
		checked.TableRetry = res.Pending
	}
	d, err := policy.ContinueRoute(checked)
	if d.Reason != contract.ReasonHold && d.Selected != nil && d.Selected.Model == contract.CatalogName(p.M) && contract.StateEffort(d.Selected.Effort) == p.E {
		// Keep the decision-time fallback tier for reuse, provided it still
		// passes policy checks for this request.
		if p.FB != nil && d.Fallback != nil && string(d.Fallback.Model) == p.FB.M {
			d.Fallback.Tier = value(p.FB.Tier)
		}
		d.Selected.Tier = value(p.Tier)
	}
	return d, err
}

func derefSelection(s *policy.Selection, def policy.Selection) policy.Selection {
	if s != nil {
		return *s
	}
	return def
}

func (f *Flow) loadHolds(ctx context.Context, tenant string, in *policy.Input) error {
	var keys []string
	models, accounts := map[string]string{}, map[string]string{}
	for _, a := range in.Catalog.CandidateOrder() {
		m, _ := in.Catalog.Model(a)
		key := state.ModelHoldKey(tenant, string(m.GatewayModel))
		keys = append(keys, key)
		models[key] = string(m.GatewayModel)
		if m.Account != nil {
			key = state.AccountHoldKey(tenant, string(*m.Account))
			if _, already := accounts[key]; !already {
				keys = append(keys, key)
				accounts[key] = string(*m.Account)
			}
		}
	}
	storeCtx, stop := f.storeContext(ctx)
	defer stop()
	matches, err := f.deps.Store.Holds(storeCtx, keys)
	if err != nil {
		return err
	}
	now := f.deps.Now()
	in.HeldModels, in.HeldAccounts = map[string]time.Time{}, map[string]time.Time{}
	for k, ttl := range matches {
		if m, ok := models[k]; ok {
			in.HeldModels[m] = now.Add(ttl)
		}
		if a, ok := accounts[k]; ok {
			in.HeldAccounts[a] = now.Add(ttl)
		}
	}
	return nil
}

func (f *Flow) waitRoom(ctx context.Context, calls time.Duration) time.Duration {
	deadline, _ := ctx.Deadline()
	return max(0, time.Until(deadline)-calls*f.opts.StoreTimeout)
}

func (f *Flow) wait(ctx context.Context, hash [32]byte, in state.BeginInput) (bool, error) {
	duration := min(f.opts.BoundedWait, f.waitRoom(ctx, 3))
	if duration <= 0 {
		return false, nil
	}
	waitCtx, stop := context.WithTimeout(ctx, duration)
	defer stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	var pendingSeq uint64
	for {
		storeCtx, cancel := f.storeContext(waitCtx)
		rec, ok, err := f.deps.Store.Read(storeCtx, hash)
		cancel()
		if waitCtx.Err() != nil {
			return false, ctx.Err()
		}
		if err != nil || !ok || rec.Lin == nil {
			return false, err
		}
		old := rec.Lin
		if old.C > in.Lineage.C || old.C > math.MaxInt {
			return false, nil
		}
		hash, match := in.PrefixHash(int(old.C))
		if !match || old.H != hash {
			return false, nil
		}
		unsettled := false
		for _, p := range rec.Pend {
			if p.C == old.C && p.Exp > uint64(max(0, f.deps.Now().UnixMilli())) && p.Unsettled(rec.Pin) {
				unsettled = true
				pendingSeq = max(pendingSeq, p.Seq)
			}
		}
		if !unsettled {
			return pendingSeq > 0 && rec.Pin != nil && rec.Pin.Proposal == nil && rec.Pin.Seq >= pendingSeq, nil
		}
		select {
		case <-waitCtx.Done():
			return false, ctx.Err()
		case <-ticker.C:
		}
	}
}
