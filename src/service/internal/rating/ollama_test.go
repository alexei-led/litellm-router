package rating

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestOllamaActivityTimeoutKeepsRoute(t *testing.T) {
	route := data(t, "ollama-route-response")
	synctest.Test(t, func(t *testing.T) {
		cfg := config(ollamaAPI)
		cfg.TimeoutMS = 1000
		calls := 0
		c := newClient(t, cfg, doFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls%2 == 1 {
				time.Sleep(600 * time.Millisecond)
				return reply(200, route), nil
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}), time.Now)
		for i := range 6 {
			start := time.Now()
			answer, err := c.Rate(t.Context(), Request{Activity: true})
			if err != nil || answer.Tier != contract.TierMedium || answer.Act != contract.ActivityUncertain || calls != 2*(i+1) {
				t.Errorf("rating %d: advice=%+v error=%v calls=%d", i, answer, err, calls)
			}
			if elapsed := time.Since(start); elapsed != time.Second {
				t.Errorf("rating %d: elapsed=%v, want 1s", i, elapsed)
			}
		}
	})
}

func TestOllamaActivityParentCancellation(t *testing.T) {
	route := data(t, "ollama-route-response")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	c := newClient(t, config(ollamaAPI), doFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return reply(200, route), nil
		}
		cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	}), time.Now)
	_, err := c.Rate(ctx, Request{Activity: true})
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.Canceled) || calls != 2 {
		t.Fatalf("error=%v calls=%d", err, calls)
	}
}

func TestOllamaAttempts(t *testing.T) {
	route := data(t, "ollama-route-response")
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		timeoutMS int
		want      error
		calls     int
	}{
		{"wrong first token", 200, `{"logprobs":[{"top_logprobs":[{"token":"unrecognized","logprob":0}]},{"top_logprobs":[{"token":"A","logprob":0}]}]}`, 5000, ErrMalformed, 1},
		{"retry uses second attempt", 503, "", 5000, nil, 2},
		{"not enough time for activity", 200, route, 250, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			cfg := config(ollamaAPI)
			cfg.TimeoutMS = tc.timeoutMS
			c := newClient(t, cfg, doFunc(func(*http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return reply(tc.status, tc.body), nil
				}
				return reply(200, route), nil
			}), time.Now)
			answer, err := c.Rate(t.Context(), Request{Activity: true})
			if !errors.Is(err, tc.want) || calls != tc.calls {
				t.Fatalf("advice=%+v error=%v calls=%d", answer, err, calls)
			}
			if err == nil && (answer.Tier != contract.TierMedium || answer.Act != contract.ActivityUncertain) {
				t.Fatalf("advice=%+v", answer)
			}
		})
	}
}
