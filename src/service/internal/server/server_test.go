package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
)

const testKey = "test-key-not-secret"
const testNowMS = 1700000000000

func testNow() time.Time { return time.UnixMilli(testNowMS) }

type fakeFlow struct {
	keys  Keys
	down  bool
	route func(context.Context, contract.RouteRequest) (contract.RouteReply, error)
}

func (f fakeFlow) Route(ctx context.Context, req contract.RouteRequest) (contract.RouteReply, error) {
	if f.route != nil {
		return f.route(ctx, req)
	}
	if f.down && req.Identity.Session != nil {
		return contract.RouteReply{}, fmt.Errorf("store: %w", contract.ErrUnavailable)
	}
	return contract.RouteReply{
		DecisionID: "018bcfe5-6800-7000-8000-000000000001", Reason: contract.ReasonNoScope,
		Patch: []contract.Patch{}, History: []contract.History{}, Fallbacks: []contract.Fallback{},
		Receipt: "AQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAYvP5WgAcACAAAAAAAAAAAGLz-VoAHAAgAAAAAAAAAMAAAAAAAAAAAt0ZW5hbnQtdGVzdP9-mKi5vZ9Z-WEThqFC80k",
	}, nil
}

func (f fakeFlow) Outcome(_ context.Context, req contract.Outcome) error { return f.event(req.Receipt) }
func (f fakeFlow) Attempt(_ context.Context, req contract.Attempt) error { return f.event(req.Receipt) }
func (f fakeFlow) Counters() map[string]uint64                           { return map[string]uint64{"cost_unknown": 7} }

func (f fakeFlow) event(text string) error {
	claims, err := receipt.New(f.keys.Current, f.keys.Previous).Verify(text)
	if err != nil {
		return err
	}
	if f.down && claims.ScopeHash != ([32]byte{}) {
		return contract.ErrUnavailable
	}
	return nil
}

func loadCase(t *testing.T, name string) *fixture.HTTPCase {
	t.Helper()
	v, err := fixture.Load(t.Context(), "http/"+name+".json")
	if err != nil {
		t.Fatal(err)
	}
	return v.(*fixture.HTTPCase)
}

func TestHTTPFixtures(t *testing.T) {
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "fixtures", "http", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("HTTP fixtures: %v", err)
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		t.Run(name, func(t *testing.T) {
			f := loadCase(t, name)
			keys := Keys{Current: []byte(f.Key)}
			if f.PreviousKey != nil {
				keys.Previous = []byte(*f.PreviousKey)
			}
			h := New(Deps{Flow: fakeFlow{keys: keys, down: f.Redis != nil && *f.Redis == "down"}, Keys: keys, Now: func() time.Time { return time.UnixMilli(f.NowMS) }}, Options{}).Handler()
			body := ""
			if f.Request.Body != nil {
				body = *f.Request.Body
			} else {
				body = strings.Repeat(" ", *f.Request.BodySize)
			}
			send := func() *httptest.ResponseRecorder {
				r := httptest.NewRequestWithContext(t.Context(), f.Request.Method, f.Request.Path, strings.NewReader(body))
				for k, v := range f.Request.Headers {
					r.Header.Set(k, v)
				}
				return response(h, r)
			}
			if f.Replay != nil && *f.Replay {
				want := http.StatusOK
				if f.Redis != nil {
					want = http.StatusServiceUnavailable
				}
				if first := send(); first.Code != want {
					t.Fatalf("first request = %d, want %d", first.Code, want)
				}
			}
			got := send()
			if f.Expect.Error != nil {
				checkError(t, got, f.Expect.Status, *f.Expect.Error)
				return
			}
			if got.Code != f.Expect.Status {
				t.Fatalf("status = %d, want %d (%s)", got.Code, f.Expect.Status, got.Body)
			}
			if got.Code == http.StatusNoContent && got.Body.Len() != 0 {
				t.Fatalf("204 body: %s", got.Body)
			}
			if got.Code == http.StatusOK {
				if _, err := contract.Decode[contract.RouteReply](got.Body.Bytes()); err != nil {
					t.Fatalf("route reply: %v", err)
				}
			}
		})
	}
}

func response(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func checkError(t *testing.T, w *httptest.ResponseRecorder, status int, code contract.ErrorCode) {
	t.Helper()
	want := fmt.Sprintf("{\"error\":%q}", code)
	if w.Code != status || strings.TrimSpace(w.Body.String()) != want || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("got %d %q %q, want %d %s application/json", w.Code, w.Body, w.Header().Get("Content-Type"), status, want)
	}
}

func signed(path, body string, ms int64) *http.Request {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(body))
	ts := strconv.FormatInt(ms, 10)
	mac := hmac.New(sha256.New, []byte(testKey))
	_, _ = fmt.Fprintf(mac, "%s\nPOST\n%s\n%s", ts, path, body) // The in-memory writer cannot fail.
	r.Header.Set("x-router-ts", ts)
	r.Header.Set("x-router-contract", "2")
	r.Header.Set("x-router-sig", hex.EncodeToString(mac.Sum(nil)))
	return r
}

func testServer(f fakeFlow) *Server {
	keys := Keys{Current: []byte(testKey)}
	f.keys = keys
	return New(Deps{Flow: f, Keys: keys, Now: testNow}, Options{})
}

func TestToolResultSizeHTTPValidation(t *testing.T) {
	body := *loadCase(t, "valid-signature").Request.Body
	for _, tc := range []struct {
		name, value string
		valid       bool
	}{
		{"older adapter", "", true},
		{"maximum", `,"tool_result_chars":2147483647`, true},
		{"negative", `,"tool_result_chars":-1`, false},
		{"over maximum", `,"tool_result_chars":2147483648`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := strings.Replace(body, `"max_tokens":32`, `"max_tokens":32`+tc.value, 1)
			if tc.value != "" && payload == body {
				t.Fatal("fixture missing max_tokens")
			}
			got := response(testServer(fakeFlow{}).Handler(), signed(routePath, payload, testNowMS))
			if tc.valid {
				if got.Code != http.StatusOK {
					t.Fatalf("got %d %s", got.Code, got.Body)
				}
			} else {
				checkError(t, got, http.StatusBadRequest, contract.ErrorInvalidRequest)
			}
		})
	}
}

func TestBodyLimits(t *testing.T) {
	for _, tc := range []struct {
		path, fixture string
		limit, want   int
	}{
		{routePath, "valid-signature", 8 << 20, 200}, {attemptPath, "attempt", 64 << 10, 204}, {outcomePath, "bad-receipt", 64 << 10, 401},
	} {
		t.Run(tc.path, func(t *testing.T) {
			body := *loadCase(t, tc.fixture).Request.Body
			body += strings.Repeat(" ", tc.limit-len(body))
			h := testServer(fakeFlow{}).Handler()
			if got := response(h, signed(tc.path, body, testNowMS)); got.Code != tc.want {
				t.Fatalf("limit: %d %s", got.Code, got.Body)
			}
			r := signed(tc.path, body+" ", testNowMS)
			r.ContentLength = -1
			checkError(t, response(h, r), 413, contract.ErrorTooLarge)
		})
	}
}

func TestTimestampBounds(t *testing.T) {
	t.Parallel()
	body := *loadCase(t, "valid-signature").Request.Body
	h := testServer(fakeFlow{}).Handler()
	for _, tc := range []struct {
		offset int64
		want   int
	}{{-30001, 401}, {-30000, 200}, {30000, 200}, {30001, 401}} {
		if got := response(h, signed(routePath, body, testNowMS+tc.offset)); got.Code != tc.want {
			t.Errorf("offset %d: %d, want %d", tc.offset, got.Code, tc.want)
		}
	}
	for _, tc := range []struct{ header, value string }{
		{"x-router-ts", ""}, {"x-router-ts", "abc"}, {"x-router-ts", "9223372036854775808"},
		{"x-router-sig", ""}, {"x-router-sig", strings.Repeat("g", 64)},
	} {
		r := signed(routePath, body, testNowMS)
		r.Header.Set(tc.header, tc.value)
		checkError(t, response(h, r), 401, contract.ErrorBadSignature)
	}
}

func TestReplayConcurrent(t *testing.T) {
	body := *loadCase(t, "valid-signature").Request.Body
	h := testServer(fakeFlow{}).Handler()
	var accepted atomic.Int32
	for i := range 12 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			r := signed(routePath, body, testNowMS)
			if i%2 == 0 {
				r.Header.Set("x-router-sig", strings.ToUpper(r.Header.Get("x-router-sig")))
			}
			got := response(h, r)
			if got.Code == 200 {
				accepted.Add(1)
			} else {
				checkError(t, got, 401, contract.ErrorBadSignature)
			}
		})
	}
	t.Cleanup(func() {
		if n := accepted.Load(); n != 1 {
			t.Errorf("accepted %d copies, want 1", n)
		}
	})
}

func TestReplayExpiry(t *testing.T) {
	t.Parallel()
	now := testNow()
	keys := Keys{Current: []byte(testKey)}
	s := New(Deps{Flow: fakeFlow{}, Keys: keys, Now: func() time.Time { return now }}, Options{})
	h := s.Handler()
	body := *loadCase(t, "valid-signature").Request.Body
	for _, offset := range []int64{0, 30000, 30001} {
		now = time.UnixMilli(testNowMS + offset)
		if got := response(h, signed(routePath, body, testNowMS)); (got.Code == 200) != (offset == 0) {
			t.Fatalf("offset %d: %d", offset, got.Code)
		}
	}
	now = now.Add(time.Second)
	if got := response(h, signed(routePath, body, now.UnixMilli())); got.Code != 200 {
		t.Fatalf("fresh request: %d", got.Code)
	}
	if n := len(s.replay.seen); n != 1 {
		t.Fatalf("replay cache has %d entries, want only the fresh one", n)
	}
}

func TestTimestampExpiresDuringAdmission(t *testing.T) {
	t.Parallel()
	body := *loadCase(t, "valid-signature").Request.Body
	calls := 0
	now := func() time.Time {
		calls++
		// The initial check sees the inclusive boundary; admission sees expiry.
		if calls <= 2 {
			return time.UnixMilli(testNowMS + windowMS)
		}
		return time.UnixMilli(testNowMS + windowMS + 1)
	}
	h := New(Deps{Flow: fakeFlow{}, Keys: Keys{Current: []byte(testKey)}, Now: now}, Options{}).Handler()
	checkError(t, response(h, signed(routePath, body, testNowMS)), http.StatusUnauthorized, contract.ErrorBadSignature)
}

func TestFlowFailures(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		body := *loadCase(t, "valid-signature").Request.Body
		var logs bytes.Buffer
		var stage int
		keys := Keys{Current: []byte(testKey)}
		f := fakeFlow{route: func(ctx context.Context, _ contract.RouteRequest) (contract.RouteReply, error) {
			stage++
			switch stage {
			case 1:
				return contract.RouteReply{}, errors.New("synthetic private input")
			case 2:
				panic("synthetic private input")
			case 3:
				return contract.RouteReply{}, fmt.Errorf("admission: %w", contract.ErrInvalidRequest)
			case 4:
				<-ctx.Done()
				return (fakeFlow{}).Route(ctx, contract.RouteRequest{})
			case 5:
				return contract.RouteReply{Patch: []contract.Patch{{Value: json.RawMessage("{")}}}, nil
			default:
				return (fakeFlow{}).Route(ctx, contract.RouteRequest{})
			}
		}}
		h := New(Deps{Flow: f, Keys: keys, Now: testNow, Logger: slog.New(slog.NewTextHandler(&logs, nil))}, Options{RequestTimeout: time.Second}).Handler()
		for i, want := range []int{503, 503, 400, 200, 503, 200} {
			got := response(h, signed(routePath, body, testNowMS+int64(i)))
			if want == 503 {
				checkError(t, got, want, contract.ErrorUnavailable)
			} else if want == 400 {
				checkError(t, got, want, contract.ErrorInvalidRequest)
			} else if got.Code != want {
				t.Fatalf("got %d, want %d", got.Code, want)
			}
		}
		if strings.Contains(logs.String(), "synthetic private input") || strings.Count(logs.String(), "unexpected flow failure") != 3 {
			t.Fatalf("unexpected log contents: %s", &logs)
		}
		page := response(h, httptest.NewRequestWithContext(t.Context(), "GET", "/metrics", nil)).Body.String()
		if !strings.Contains(page, "router_http_unexpected_flow_errors_total 3\n") {
			t.Fatal(page)
		}
	})
}

func TestProbesMethodsAndMetrics(t *testing.T) {
	t.Parallel()
	ready := false
	body := *loadCase(t, "valid-signature").Request.Body
	now := testNow()
	h := New(Deps{Flow: fakeFlow{route: func(ctx context.Context, req contract.RouteRequest) (contract.RouteReply, error) {
		now = now.Add(5 * time.Millisecond)
		return (fakeFlow{}).Route(ctx, req)
	}}, Keys: Keys{Current: []byte(testKey)}, Now: func() time.Time { return now }, Ready: func() bool { return ready }}, Options{}).Handler()
	for _, tc := range []struct {
		method, path string
		want         int
		body         string
	}{
		{"GET", "/healthz", 200, "ok\n"}, {"GET", "/readyz", 503, "not ready\n"},
		{"GET", routePath, 405, ""}, {"GET", outcomePath, 405, ""}, {"GET", attemptPath, 405, ""},
		{"POST", "/metrics", 405, ""}, {"POST", "/foo", 404, ""},
	} {
		got := response(h, httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil))
		if tc.body == "" {
			checkError(t, got, tc.want, contract.ErrorInvalidRequest)
		} else if got.Code != tc.want || got.Body.String() != tc.body {
			t.Errorf("%s %s: %d %q", tc.method, tc.path, got.Code, got.Body)
		}
	}
	ready = true
	if got := response(h, httptest.NewRequestWithContext(t.Context(), "GET", "/readyz", nil)); got.Code != 200 || got.Body.String() != "ok\n" {
		t.Fatal(got.Code, got.Body)
	}
	withoutKeys := New(Deps{Flow: fakeFlow{}, Ready: func() bool { return true }}, Options{}).Handler()
	if got := response(withoutKeys, httptest.NewRequestWithContext(t.Context(), "GET", "/readyz", nil)); got.Code != 503 {
		t.Fatal(got.Code)
	}
	for i, want := range []int{200, 401} {
		if got := response(h, signed(routePath, body, testNowMS)); got.Code != want {
			t.Fatalf("attempt %d: %d", i, got.Code)
		}
	}
	metrics := response(h, httptest.NewRequestWithContext(t.Context(), "GET", "/metrics", nil))
	if metrics.Code != 200 || metrics.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("metrics: %d %v", metrics.Code, metrics.Header())
	}
	lines := strings.Split(metrics.Body.String(), "\n")
	values := make(map[string]string)
	for _, line := range lines {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, " ")
		if !ok {
			t.Fatalf("malformed sample: %s", line)
		}
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			t.Fatal(err)
		}
		values[name] = value
	}
	for name, want := range map[string]string{
		`router_http_requests_total{endpoint="/v1/route",status="200"}`: "1",
		`router_http_requests_total{endpoint="/v1/route",status="401"}`: "1",
		`router_http_requests_total{endpoint="other",status="404"}`:     "1",
		"router_http_replay_rejections_total":                           "1", "router_cost_unknown_total": "7",
		`router_http_route_duration_seconds_bucket{le="0.002"}`: "1",
		`router_http_route_duration_seconds_bucket{le="0.005"}`: "2",
		`router_http_route_duration_seconds_bucket{le="+Inf"}`:  "2",
		"router_http_route_duration_seconds_count":              "2", "router_http_route_duration_seconds_sum": "0.005",
	} {
		if got := values[name]; got != want {
			t.Errorf("%s = %q, want %s", name, got, want)
		}
	}
}
