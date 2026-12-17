package flow

import (
	"context"
	"fmt"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func (f *Flow) Outcome(ctx context.Context, event contract.Outcome) error {
	if err := event.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	var arrived time.Time
	if f.deps.Timing != nil {
		arrived = f.deps.Now()
	}
	claims, err := f.verify(event.Receipt)
	if err != nil {
		return err
	}
	if f.deps.Timing != nil {
		f.deps.Timing("outcome_arrival", claims.AttemptID, arrived)
	}
	c, claimed, err := f.claim(ctx, claims, state.EventKey("o", claims.Tenant, claims.AttemptID))
	if err != nil || !claimed {
		return err
	}
	if !stateless(claims) {
		if err = f.settle(ctx, claims, c, event); err != nil {
			f.eventLost.Add(1)
			return nil //nolint:nilerr // Unavailable event storage must not fail the caller.
		}
	}
	f.enqueue(records.NewOutcome(records.Tenant(claims.Tenant), records.DecisionID(claims.DecisionID), records.AttemptID(claims.AttemptID), event, false))
	return nil
}

func (f *Flow) settle(ctx context.Context, claims receipt.Claims, c *catalog.Catalog, event contract.Outcome) error {
	in := state.SettleInput{AttemptID: claims.AttemptID, Kind: event.Kind, Usage: event.Usage, OutputFingerprint: event.OutputFingerprint, ScopeTTL: c.State().ScopeTTL}
	if event.Kind == contract.OutcomeSuccess && event.Served != nil {
		storeCtx, stop := f.storeContext(ctx)
		rec, ok, err := f.deps.Store.Read(storeCtx, claims.ScopeHash)
		stop()
		if err != nil {
			return err
		}
		p, found := rec.Pend[claims.AttemptID]
		if !ok || !found {
			return nil
		}
		served := event.Served
		var m catalog.Model
		if served.ModelGroup == p.M || p.FB != nil && served.ModelGroup == p.FB.M {
			// A removed staged group retains its identity even if the current
			// catalog maps the reported ID to another group.
			_, m, _ = modelForGroup(c, served.ModelGroup)
		} else {
			m = eventModel(c, served.ModelGroup, served.ModelID)
		}
		route := state.ServedRoute{Model: served.ModelGroup}
		if m.GatewayModel != "" {
			route.Known, route.Own = true, new(m.RequiresOwnHistory)
			route.Model, route.Domain, route.Provider = string(m.GatewayModel), string(m.Domain), string(m.Provider)
			// The catalog has no deployment ID. Both arms use the gateway
			// group as the finest route-time identity, with deployment unset.
			effort := p.E
			if p.FB != nil && p.M != route.Model && p.FB.M == route.Model {
				effort = p.FB.E
			}
			alias, _ := c.AliasForGroup(m.GatewayModel)
			stagedTarget := route.Model == p.M || (p.FB != nil && p.FB.M == route.Model)
			if !p.EffortBeta || stagedTarget && m.NativeEffortBeta() {
				cache := policy.EffectiveEffortCache(m, c.CacheFor(alias), p.EffortBeta)
				route.CacheIdentity = policy.CacheIdentity(m, "", contract.Effort(effort), cache)
			}
		} else {
			f.eventAttributionUnknown.Add(1)
		}
		if route.Model == p.M || (p.FB != nil && route.Model == p.FB.M) {
			route.Domain = p.D
		}
		in.Served = &route
	}
	storeCtx, stop := f.storeContext(ctx)
	defer stop()
	result, err := f.deps.Store.Settle(storeCtx, claims.ScopeHash, in)
	if f.deps.Timing != nil && err == nil && result.Applied {
		f.deps.Timing("settle_return", claims.AttemptID, f.deps.Now())
	}
	return err
}

func (f *Flow) Attempt(ctx context.Context, event contract.Attempt) error {
	if err := event.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	claims, err := f.verify(event.Receipt)
	if err != nil {
		return err
	}
	depth := "0"
	if event.FallbackDepth != nil {
		depth = "1"
	}
	c, claimed, err := f.claim(ctx, claims, state.EventKey("a", claims.Tenant, claims.AttemptID, event.ModelID, depth))
	if err != nil || !claimed {
		return err
	}
	if c != nil {
		m := eventModel(c, event.ModelGroup, event.ModelID)
		if m.GatewayModel == "" {
			f.eventAttributionUnknown.Add(1)
		} else {
			if d := c.Holds()[value(event.ErrorClass)]; d > 0 {
				if err = f.hold(ctx, claims.Tenant, m, d); err != nil {
					f.eventLost.Add(1)
					if stateless(claims) {
						f.statelessStoreErrors.Add(1)
					}
					return nil
				}
			}
		}
	}
	f.enqueue(records.NewAttempt(records.Tenant(claims.Tenant), records.DecisionID(claims.DecisionID), records.AttemptID(claims.AttemptID), event, false))
	return nil
}

func (f *Flow) hold(ctx context.Context, tenant string, m catalog.Model, d time.Duration) error {
	set := func(key string) error {
		storeCtx, stop := f.storeContext(ctx)
		defer stop()
		return f.deps.Store.SetHold(storeCtx, key, d)
	}
	if err := set(state.ModelHoldKey(tenant, string(m.GatewayModel))); err != nil {
		return err
	}
	// Use the same account key that is read for every candidate in the quota group.
	if m.Account != nil {
		return set(state.AccountHoldKey(tenant, string(*m.Account)))
	}
	return nil
}

func (f *Flow) verify(token string) (receipt.Claims, error) {
	c, err := f.deps.Receipt.Verify(token)
	if err != nil || !contract.ValidTenant(c.Tenant) {
		return receipt.Claims{}, ErrBadSignature
	}
	return c, nil
}

func stateless(c receipt.Claims) bool { return c.ScopeHash == ([32]byte{}) && c.Sequence == 0 }

func (f *Flow) claim(ctx context.Context, claims receipt.Claims, key string) (*catalog.Catalog, bool, error) {
	c, ok := f.deps.Catalogs.Get(claims.Tenant)
	if !ok && !stateless(claims) {
		return nil, false, ErrUnavailable
	}
	ttl := 10 * time.Minute // The default pending TTL, for stateless receipts after catalog removal.
	if ok {
		ttl = c.State().PendingTTL
	}
	if f.deps.Store == nil {
		if !stateless(claims) {
			return nil, false, ErrUnavailable
		}
		f.statelessStoreErrors.Add(1)
		return nil, true, nil
	}
	storeCtx, stop := f.storeContext(ctx)
	defer stop()
	claimed, err := f.deps.Store.Claim(storeCtx, key, ttl)
	if err != nil {
		if !stateless(claims) {
			return nil, false, unavailable(err)
		}
		f.statelessStoreErrors.Add(1)
		return nil, true, nil
	}
	if !claimed {
		f.eventDuplicates.Add(1)
	}
	return c, claimed, nil
}

// eventModel resolves reported names before considering the deployment ID.
// Routed aliases and literal gateway groups are disjoint (contract §8).
func eventModel(c *catalog.Catalog, group, id string) catalog.Model {
	if target, ok := c.AliasDefault(group); ok {
		group = string(target)
	}
	if _, m, ok := modelForGroup(c, group); ok {
		return m
	}
	if id == "" {
		return catalog.Model{}
	}
	var byID catalog.Model
	for _, alias := range c.CandidateOrder() {
		m, _ := c.Model(alias)
		if string(m.ID) == id {
			if byID.GatewayModel != "" {
				return catalog.Model{}
			}
			byID = m
		}
	}
	return byID
}
