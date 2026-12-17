package flow

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
)

// NewRaters builds clients from their admitted catalog config and keeps one
// client (and its breaker) per tenant. A catalog change replaces the client.
func NewRaters(deps rating.Deps) Raters {
	return &tenantRaters{deps: deps, clients: make(map[string]tenantRater)}
}

type tenantRaters struct {
	mu      sync.Mutex
	deps    rating.Deps
	clients map[string]tenantRater
}

type tenantRater struct {
	config catalog.ClientConfig
	client rating.Client
}

func (r *tenantRaters) Client(tenant string, cfg catalog.ClientConfig) rating.Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	if prior, ok := r.clients[tenant]; ok && sameConfig(prior.config, cfg) {
		return prior.client
	}
	client, err := rating.New(cfg, r.deps)
	if err != nil {
		return nil
	}
	if cfg.Key != nil {
		cfg.Key = new(*cfg.Key)
	}
	r.clients[tenant] = tenantRater{cfg, client}
	return client
}

// KeepWarmClassifiers checks existing clients against the current catalog.
// Probes run concurrently with a bounded fan-out, and all finish before return.
// The onError callback must be safe for concurrent use.
func KeepWarmClassifiers(ctx context.Context, raters Raters, catalogs Catalogs, onError func(error)) {
	r, ok := raters.(*tenantRaters)
	if !ok {
		return
	}
	r.mu.Lock()
	tenants := slices.Collect(maps.Keys(r.clients))
	r.mu.Unlock()

	// A slow tenant must not hold up all others, or start unbounded work.
	const probeConcurrency = 8
	slots := make(chan struct{}, probeConcurrency)
	var probes sync.WaitGroup
	defer probes.Wait()
	for _, tenant := range tenants {
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		probes.Go(func() {
			defer func() { <-slots }()
			if err := r.keepWarm(ctx, tenant, catalogs); err != nil && ctx.Err() == nil {
				onError(err)
			}
		})
	}
}

func (r *tenantRaters) keepWarm(ctx context.Context, tenant string, catalogs Catalogs) error {
	cfg, ok := catalogs.Get(tenant)
	if !ok || cfg.Rollout().State == contract.RolloutOff {
		return nil
	}
	classifier := cfg.Classifier()
	if classifier.Active == nil {
		return nil
	}
	entry := classifier.Clients[*classifier.Active]
	entry.TimeoutMS = classifier.TimeoutMS
	r.mu.Lock()
	current, ok := r.clients[tenant]
	r.mu.Unlock()
	if !ok || !sameConfig(current.config, entry) {
		return nil
	}
	return rating.KeepWarmIfIdle(ctx, current.client, classifier.MaxTextChars)
}

func sameConfig(a, b catalog.ClientConfig) bool {
	aKey, bKey := value(a.Key), value(b.Key)
	a.Key, b.Key = nil, nil
	return a == b && aKey == bKey
}
