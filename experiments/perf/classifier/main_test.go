package main

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, io.ErrShortWrite }

func TestRun(t *testing.T) {
	const jev = `{"answers":{"route":{"type":"choice","choice":"uncertain","confidence":0.8,"probabilities":{"micro":0,"low":0,"medium":0,"high":0.1,"uncertain":0.9}}}}`
	const ollama = `{"logprobs":[{"top_logprobs":[{"token":"A","logprob":0}]}]}`
	for _, tc := range []struct {
		name                string
		status              int
		failWrite           bool
		wantJev, wantOllama int
		wantError           string
	}{
		{"success", http.StatusOK, false, 20, 20, ""},
		{"auth", http.StatusUnauthorized, false, 1, 0, "jev call 1 failed: HTTP 401"},
		{"unavailable", http.StatusServiceUnavailable, false, 1, 0, "jev call 1 failed: HTTP 503"},
		{"output failure", http.StatusOK, true, 1, 0, "write measurement: short write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var jevCalls, ollamaCalls int
			clock := time.Unix(0, 0)
			transport := transportFunc(func(req *http.Request) (*http.Response, error) {
				defer func() { _ = req.Body.Close() }()
				var body string
				switch req.URL.Hostname() {
				case "api.typesafe.ai":
					jevCalls++
					clock = clock.Add(time.Duration(jevCalls) * time.Millisecond)
					body = jev
				case "127.0.0.1":
					ollamaCalls++
					clock = clock.Add(time.Duration(21-ollamaCalls) * time.Millisecond)
					body = ollama
				default:
					return nil, errors.New("unexpected endpoint")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			var output strings.Builder
			var out io.Writer = &output
			if tc.failWrite {
				out = failedWriter{}
			}
			err := run(t.Context(), out, transport, func(name string) (string, bool) { return "synthetic-key", name == "TYPESAFE_API_KEY" }, func() time.Time { return clock })
			if (err == nil && tc.wantError != "") || (err != nil && err.Error() != tc.wantError) {
				t.Fatalf("error = %v; want %q", err, tc.wantError)
			}
			if jevCalls != tc.wantJev || ollamaCalls != tc.wantOllama {
				t.Fatalf("request counts = %d/%d; want %d/%d", jevCalls, ollamaCalls, tc.wantJev, tc.wantOllama)
			}
			if tc.wantError == "" {
				for _, want := range []string{"jev 01 1.000 ms ok", "ollama 01 20.000 ms ok", "jev p50=10.000 ms p95=19.000 ms max=20.000 ms", "ollama p50=10.000 ms p95=19.000 ms max=20.000 ms"} {
					if !strings.Contains(output.String(), want) {
						t.Errorf("missing %q in output", want)
					}
				}
			}
		})
	}
}
