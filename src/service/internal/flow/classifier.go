package flow

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func ratingRequest(view protocol.TurnView, c *catalog.Catalog, cfg catalog.ClassifierConfig, prefixes []string) rating.Request {
	var in rating.Input
	last, ok := view.Last()
	if ok {
		for index, m := range view.Messages[:last.Ordinal+1] {
			if index == last.Ordinal {
				if m.Role == "user" {
					in.Current = view.TextBlocks(index)
				}
			} else {
				in.Dialogue = append(in.Dialogue, rating.Message{Role: m.Role, Texts: view.TextBlocks(index)})
			}
		}
	}
	in.Routes = c.Routes()
	in.Activity = c.ActivityRouting() == contract.ActivityRoutingOn
	return rating.Prepare(in, rating.Limits{RecentTurns: cfg.RecentTurns, MaxTextChars: cfg.MaxTextChars}, prefixes)
}

const classifierWatchdogSlack = 100 * time.Millisecond

type ratingResult struct {
	advice *contract.ClassifierRating
	call   *records.ClassifierCall
}

func (f *Flow) rate(ctx context.Context, tenant string, cfg catalog.ClassifierConfig, req rating.Request, spawn bool) (*contract.ClassifierRating, *records.ClassifierCall) {
	start := f.deps.Now()
	result := records.ClassifierInactive
	var advice *contract.ClassifierRating
	if f.deps.Raters != nil && cfg.Active != nil && (!spawn || strings.TrimSpace(req.CurrentRequest) != "") {
		entry := cfg.Clients[*cfg.Active]
		entry.TimeoutMS = cfg.TimeoutMS
		if client := f.deps.Raters.Client(tenant, entry); client != nil {
			// The client owns its transport timeout and breaker accounting.
			// The later watchdog also bounds injected clients that rely on context.
			callCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutMS)*time.Millisecond+classifierWatchdogSlack)
			a, err := client.Rate(callCtx, req)
			watchdogErr := callCtx.Err()
			cancel()
			switch {
			case errors.Is(err, context.DeadlineExceeded), errors.Is(watchdogErr, context.DeadlineExceeded):
				result = records.ClassifierTimeout
			case errors.Is(err, rating.ErrBreakerOpen):
				result = records.ClassifierBreakerOpen
			case errors.Is(err, rating.ErrMalformed):
				result = records.ClassifierInvalid
			case err != nil:
				result = records.ClassifierError
			case a.Validate() != nil:
				result = records.ClassifierInvalid
			default:
				advice, result = &a, records.ClassifierOK
			}
		}
	}
	return advice, &records.ClassifierCall{LatencyMS: max(0, f.deps.Now().Sub(start).Milliseconds()), Outcome: result}
}

// A job can finish at any time, but may write late advice only after the
// request stages a settleable route. A nil handoff releases an abandoned
// lease without advice; a closed channel means no late write.
func (f *Flow) startRating(ctx context.Context, claims receipt.Claims, cfg catalog.ClassifierConfig, req rating.Request, point contract.Reason, spawn bool, ttl time.Duration) (<-chan ratingResult, chan *policy.Decision) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed != nil {
		return nil, nil
	}
	result := make(chan ratingResult, 1)
	var handoff chan *policy.Decision
	if !stateless(claims) {
		handoff = make(chan *policy.Decision, 1)
	}
	f.work.Add(1)
	go func() {
		defer f.work.Done()
		bg := context.WithoutCancel(ctx)
		a, call := f.rate(bg, claims.Tenant, cfg, req, spawn)
		result <- ratingResult{a, call}
		if handoff == nil {
			return
		}
		d, late := <-handoff
		if !late {
			return
		}
		var r *contract.Rate
		if d != nil {
			r = rateRecord(a, claims.Sequence, point, *d, f.deps.Now())
		}
		// Auto stages every eligible definite tier, even at the current raw
		// demand. Policy decides CanVote at the originating clock; the later
		// decision compares that vote with raw demand without adding it again.
		var vote *contract.VoteAdd
		if r != nil && r.T != nil && d.CanVote && !d.SuppressPolicy && (d.Escalation == nil || !d.Escalation.Consumed) && r.Tier.IsRated() {
			vote = &contract.VoteAdd{N: r.N, Add: r.Tier, K: r.K}
		}
		storeCtx, stop := f.storeContext(bg)
		defer stop()
		_, err := f.deps.Store.Rate(storeCtx, claims.ScopeHash, state.RateInput{AttemptID: claims.AttemptID, Rating: r, Vote: vote, ScopeTTL: ttl})
		if err != nil {
			f.lateRateErrors.Add(1)
		}
	}()
	return result, handoff
}

func (f *Flow) awaitRating(ctx context.Context, cfg catalog.ClassifierConfig, result <-chan ratingResult, stores time.Duration) (ratingResult, bool) {
	started := f.deps.Now()
	room := min(time.Duration(cfg.DeadlineMS)*time.Millisecond, f.waitRoom(ctx, stores)-replyMargin)
	wait, cancel := context.WithTimeout(ctx, max(0, room))
	defer cancel()
	select {
	case rate := <-result:
		return rate, false
	case <-wait.Done():
		return ratingResult{call: &records.ClassifierCall{Outcome: records.ClassifierDeadline, LatencyMS: max(0, f.deps.Now().Sub(started).Milliseconds())}}, true
	}
}

func rateRecord(a *contract.ClassifierRating, seq uint64, point contract.Reason, d policy.Decision, now time.Time) *contract.Rate {
	if a == nil {
		return nil
	}
	r := &contract.Rate{N: seq, Tier: a.Tier, Act: a.Act, Conf: a.Conf, P: a.P, Cont: a.Continuation.Value, Phase: a.Phase.Value, At: uint64(max(0, now.UnixMilli())), K: d.VoteCap}
	if point == contract.ReasonReview {
		r.Obs = new(d.Count)
	} else {
		r.T = new(d.Clock)
	}
	return r
}
