package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
)

type testIdleTransport struct{ transportFunc }

func (testIdleTransport) CloseIdleConnections() {}

func TestMeasureIdle(t *testing.T) {
	for _, failProbe := range []bool{false, true} {
		name := "cold timeout is measured"
		if failProbe {
			name = "probe HTTP error stops the run"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var jevCalls, ollamaCalls int
				transport := testIdleTransport{func(req *http.Request) (*http.Response, error) {
					defer func() { _ = req.Body.Close() }()
					status := http.StatusOK
					body := `{"answers":{"route":{"type":"choice","choice":"uncertain","confidence":0.8,"probabilities":{"micro":0,"low":0,"medium":0,"high":0.1,"uncertain":0.9}}}}`
					if req.URL.Hostname() == "127.0.0.1" {
						ollamaCalls++
						body = `{"logprobs":[{"top_logprobs":[{"token":"A","logprob":0}]}]}`
						if ollamaCalls == 3 {
							<-req.Context().Done()
							return nil, req.Context().Err()
						}
					} else {
						jevCalls++
						if failProbe && jevCalls == 4 {
							status = http.StatusServiceUnavailable
						}
					}
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				}}
				var out strings.Builder
				err := measureIdle(t.Context(), &out, transport, func(string) (string, bool) { return "synthetic-key", true })
				if !strings.Contains(out.String(), "baseline ollama first_ask=5000.000 ms outcome=timeout connection_reused=false cumulative_calls=3") {
					t.Fatalf("cold-timeout outcome missing: %s", &out)
				}
				if failProbe {
					if err == nil || err.Error() != "keep-warm jev keep-warm: HTTP 503" || jevCalls != 4 || ollamaCalls != 5 {
						t.Fatalf("first error: %v, calls=%d/%d", err, jevCalls, ollamaCalls)
					}
					return
				}
				if err != nil || jevCalls != 13 || ollamaCalls != 15 || !strings.Contains(out.String(), "cumulative_calls=15") {
					t.Fatalf("two windows: %v, calls=%d/%d; output: %s", err, jevCalls, ollamaCalls, &out)
				}
			})
		})
	}
}

func TestSingleAttemptCapsRequests(t *testing.T) {
	transport := transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	doer := singleAttempt{transport: transport, limit: 1}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := doer.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Body.Close(); err != nil {
		t.Fatal(err)
	}
	res, err = doer.Do(req)
	if res != nil {
		_ = res.Body.Close()
	}
	if err == nil || doer.attempts != 1 {
		t.Fatalf("request past budget: %v, attempts=%d", err, doer.attempts)
	}
}
