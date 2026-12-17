package rating

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

var (
	ErrUnavailable = errors.New("classifier unavailable")
	ErrMalformed   = errors.New("classifier malformed answer")
	ErrBreakerOpen = errors.New("classifier breaker open")
)

const (
	systemOneAPI      = "system-one"
	ollamaAPI         = "ollama"
	maxAnswerBytes    = 16 * 1024
	keepWarmUseWindow = 30 * time.Minute
)

// Client does not apply the 300 ms new-ask wait (contract §§4, 7.3). The caller
// owns that wait and can pass late advice to the rate transition.
type Client interface {
	Rate(context.Context, Request) (contract.ClassifierRating, error)
}

// Doer must honor the request context and issue only one request, without
// following redirects. New enforces the redirect rule for *http.Client.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

type Deps struct {
	HTTP   Doer
	Secret func(name string) (string, bool)
	Now    func() time.Time
}

type client struct {
	api, endpoint, model, key string
	timeout                   time.Duration
	deps                      Deps
	breaker                   breaker
	activityMu                sync.Mutex
	lastCall                  time.Time
	lastRealCall              time.Time
	activeCalls               int
}

// New builds a client for a catalog-approved endpoint. Secret lookup is deferred
// to Rate so a missing key is handled as an outage and can recover after rotation.
// The caller sets cfg.TimeoutMS to the effective classifier timeout for the tenant.
func New(cfg catalog.ClientConfig, deps Deps) (Client, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("%w: invalid endpoint", ErrUnavailable)
	}
	host := strings.ToLower(u.Hostname())
	local := host == "127.0.0.1" || host == "::1" || host == "localhost"
	if (u.Scheme != "https" && !(local && u.Scheme == "http")) || (cfg.API == ollamaAPI && !local) {
		return nil, fmt.Errorf("%w: endpoint not allowed", ErrUnavailable)
	}
	if cfg.API != systemOneAPI && cfg.API != ollamaAPI {
		return nil, fmt.Errorf("%w: unknown API", ErrUnavailable)
	}
	if cfg.Model == "" || cfg.TimeoutMS <= 0 || int64(cfg.TimeoutMS) > (1<<63-1)/int64(time.Millisecond) || deps.HTTP == nil || deps.Now == nil {
		return nil, fmt.Errorf("%w: incomplete client configuration", ErrUnavailable)
	}
	if hc, ok := deps.HTTP.(*http.Client); ok {
		if hc == nil {
			return nil, fmt.Errorf("%w: missing HTTP client", ErrUnavailable)
		}
		deps.HTTP = &http.Client{Transport: hc.Transport, Timeout: hc.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	c := &client{api: cfg.API, endpoint: cfg.Endpoint, model: cfg.Model, timeout: time.Duration(cfg.TimeoutMS) * time.Millisecond, deps: deps}
	if cfg.API == systemOneAPI && cfg.Key != nil {
		c.key = *cfg.Key
	}
	return c, nil
}

// Warmup sends one synthetic request using the normal client's auth and transport.
// The answer, retry budget, and breaker are independent of routing work.
func Warmup(ctx context.Context, c Client, maxTextChars int) error {
	_, err := c.Rate(ctx, warmupRequest(maxTextChars))
	return err
}

func warmupRequest(maxTextChars int) Request {
	req := Prepare(Input{Current: []string{"Router startup check."}}, Limits{MaxTextChars: maxTextChars}, nil)
	req.startup = true
	return req
}

// KeepWarmIfIdle sends one synthetic rating after a minute of idle time, but
// only within 30 minutes of the last real rating. Startup and idle probes do
// not extend that window. The default HTTP transport closes idle connections
// after 90 seconds; the caller must check often enough to leave that margin.
func KeepWarmIfIdle(ctx context.Context, r Client, maxTextChars int) error {
	c, ok := r.(*client)
	if !ok || ctx.Err() != nil {
		return nil
	}
	c.activityMu.Lock()
	now := c.deps.Now()
	if c.activeCalls != 0 || c.lastCall.IsZero() || now.Sub(c.lastCall) < time.Minute ||
		c.lastRealCall.IsZero() || now.Sub(c.lastRealCall) > keepWarmUseWindow {
		c.activityMu.Unlock()
		return nil
	}
	c.activeCalls++
	c.activityMu.Unlock()
	defer c.finishCall(true, false) // A failed probe still resets the idle clock, not the use window.
	_, err := c.rate(ctx, warmupRequest(maxTextChars))
	return err
}

func (c *client) finishCall(success, real bool) {
	c.activityMu.Lock()
	defer c.activityMu.Unlock()
	c.activeCalls--
	now := c.deps.Now()
	if success || !c.lastCall.IsZero() {
		c.lastCall = now
	}
	if real {
		c.lastRealCall = now
	}
}

func (c *client) Rate(parent context.Context, req Request) (answer contract.ClassifierRating, err error) {
	c.activityMu.Lock()
	c.activeCalls++
	c.activityMu.Unlock()
	defer func() { c.finishCall(err == nil, !req.startup) }()
	return c.rate(parent, req)
}

func (c *client) rate(parent context.Context, req Request) (answer contract.ClassifierRating, err error) {
	start := c.deps.Now()
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()
	deadline := start.Add(c.timeout)
	if err := c.timeError(ctx, deadline); err != nil {
		return answer, err
	}
	if !req.startup {
		generation, ok := c.breaker.enter(start)
		if !ok {
			return answer, fmt.Errorf("%w: %w", ErrUnavailable, ErrBreakerOpen)
		}
		defer func() { c.breaker.finish(c.deps.Now(), generation, err != nil, parent.Err() != nil) }()
	}

	var key string
	if c.api == systemOneAPI {
		if c.key == "" || c.deps.Secret == nil {
			return answer, fmt.Errorf("%w: missing key", ErrUnavailable)
		}
		var ok bool
		key, ok = c.deps.Secret(c.key)
		if !ok || strings.TrimSpace(key) == "" {
			return answer, fmt.Errorf("%w: missing key", ErrUnavailable)
		}
	}
	var body any
	if c.api == ollamaAPI {
		body = ollamaBody(c.model, req, false)
	} else {
		body = systemBody(c.model, req)
	}
	transportDeadline, _ := ctx.Deadline()
	for attempt := range 2 {
		data, retry, err := c.post(ctx, deadline, key, body)
		if err != nil {
			if retry && attempt == 0 && !req.startup {
				continue
			}
			return answer, err
		}
		if c.api == systemOneAPI {
			answer, err = parseSystem(data, req.Activity)
		} else {
			answer, err = parseOllama(data)
		}
		if stop := c.timeError(ctx, deadline); stop != nil {
			return contract.ClassifierRating{}, stop
		}
		if err == nil && c.api == ollamaAPI && req.Activity && attempt == 0 && time.Until(transportDeadline) >= activityStepMin && deadline.Sub(c.deps.Now()) >= activityStepMin {
			answer.Act = c.ollamaActivity(ctx, deadline, req)
			// The route was timely. The optional step's timeout is not a
			// route failure, but cancellation by the caller still is.
			if err := parent.Err(); err != nil {
				return contract.ClassifierRating{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
			}
		}
		return answer, err
	}
	return answer, ErrUnavailable
}

func (c *client) ollamaActivity(ctx context.Context, deadline time.Time, req Request) contract.Activity {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if data, _, err := c.post(ctx, deadline, "", ollamaBody(c.model, req, true)); err == nil {
		if act, ok := parseOllamaActivity(data); ok && c.timeError(ctx, deadline) == nil {
			return act
		}
	}
	return contract.ActivityUncertain
}

func (c *client) timeError(ctx context.Context, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if !c.deps.Now().Before(deadline) {
		return fmt.Errorf("%w: %w", ErrUnavailable, context.DeadlineExceeded)
	}
	return nil
}

func (c *client) post(ctx context.Context, deadline time.Time, key string, body any) ([]byte, bool, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, false, fmt.Errorf("%w: encode request", ErrUnavailable)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, false, fmt.Errorf("%w: build request", ErrUnavailable)
	}
	// A replayable body can trigger a transparent Transport retry. Rate owns
	// the attempt budget and supplies a fresh body on its explicit retry.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if err := c.timeError(ctx, deadline); err != nil {
		return nil, false, err
	}
	res, err := c.deps.HTTP.Do(req)
	if err != nil || res == nil {
		if stop := c.timeError(ctx, deadline); stop != nil {
			return nil, false, stop
		}
		// Transport errors can include a URL or credentials.
		return nil, false, fmt.Errorf("%w: transport", ErrUnavailable)
	}
	if res.Body != nil {
		defer func() { _ = res.Body.Close() }() // Best-effort cleanup after use.
	}
	if err := c.timeError(ctx, deadline); err != nil {
		return nil, false, err
	}
	status := res.StatusCode
	if status < 200 || status >= 300 {
		retry := status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 && status < 600
		return nil, retry, fmt.Errorf("%w: HTTP %d", ErrUnavailable, status)
	}
	if res.Body == nil {
		return nil, false, ErrMalformed
	}
	data, err = io.ReadAll(io.LimitReader(res.Body, maxAnswerBytes+1))
	if stop := c.timeError(ctx, deadline); stop != nil {
		return nil, false, stop
	}
	if err != nil {
		return nil, false, fmt.Errorf("%w: read response", ErrUnavailable)
	}
	if len(data) > maxAnswerBytes {
		return nil, false, ErrMalformed
	}
	return data, false, nil
}
