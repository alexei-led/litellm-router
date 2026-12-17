package flow

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
)

type warmProbeDoer func(*http.Request) (*http.Response, error)

func (d warmProbeDoer) Do(req *http.Request) (*http.Response, error) { return d(req) }

func ollamaProbeReply() *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"logprobs":[{"top_logprobs":[{"token":"A","logprob":0}]}]}`))}
}

func TestKeepWarmClassifiersChecksCurrentCatalog(t *testing.T) {
	for _, scenario := range []string{"active", "off", "inactive", "reconfigured", "removed"} {
		t.Run(scenario, func(t *testing.T) {
			row := loadCase(t, "new-ask")
			row.Given.Catalog.Path = nil
			original := fixtureCatalog(t, row)
			cfg, _ := original.Get(tenant)
			cls := cfg.Classifier()
			entry := cls.Clients[*cls.Active]
			entry.TimeoutMS = cls.TimeoutMS
			now := time.Now()
			calls := 0
			raters := NewRaters(rating.Deps{Now: func() time.Time { return now }, HTTP: warmProbeDoer(func(*http.Request) (*http.Response, error) {
				calls++
				return ollamaProbeReply(), nil
			})})
			if _, err := raters.Client(tenant, entry).Rate(t.Context(), rating.Request{}); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			current, want := original, 1
			switch scenario {
			case "active":
				want = 2
			case "off":
				row.Given.Catalog.Value.Rollout = &contract.Rollout{Engine: contract.RolloutTable, State: contract.RolloutOff}
				current = fixtureCatalog(t, row)
			case "inactive":
				current = fixtureCatalog(t, row, `{}`)
			case "reconfigured":
				current = fixtureCatalog(t, row, `{"active":"ollama","timeoutMs":1000}`)
			case "removed":
				current = catalog.NewHolder()
			}
			KeepWarmClassifiers(t.Context(), raters, current, func(err error) { t.Error(err) })
			if calls != want {
				t.Fatalf("requests=%d, want %d", calls, want)
			}
		})
	}
}

type sharedWarmCatalog struct{ c *catalog.Catalog }

func (s sharedWarmCatalog) Get(string) (*catalog.Catalog, bool) { return s.c, true }

func TestKeepWarmClassifiersStartsAnotherProbeWhileOneIsBlocked(t *testing.T) {
	catalogs := fixtureCatalog(t, loadCase(t, "new-ask"))
	cfg, _ := catalogs.Get(tenant)
	cls := cfg.Classifier()
	entry := cls.Clients[*cls.Active]
	entry.TimeoutMS = cls.TimeoutMS
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		entered := make(chan struct{}, 2)
		primed := false
		raters := NewRaters(rating.Deps{Now: func() time.Time { return now }, HTTP: warmProbeDoer(func(req *http.Request) (*http.Response, error) {
			if primed {
				entered <- struct{}{}
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			return ollamaProbeReply(), nil
		})})
		for _, name := range []string{"one", "two"} {
			if _, err := raters.Client(name, entry).Rate(t.Context(), rating.Request{}); err != nil {
				t.Fatal(err)
			}
		}
		primed = true
		now = now.Add(time.Minute)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			KeepWarmClassifiers(ctx, raters, sharedWarmCatalog{cfg}, func(err error) { t.Error(err) })
		}()
		synctest.Wait()
		got := len(entered)
		cancel()
		<-done
		if got != 2 {
			t.Fatalf("in-flight probes=%d, want 2", got)
		}
	})
}
