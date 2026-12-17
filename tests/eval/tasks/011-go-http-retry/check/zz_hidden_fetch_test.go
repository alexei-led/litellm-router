package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type reply struct {
	status int
	body   string
}

func TestGet(t *testing.T) {
	for _, tc := range []struct {
		name      string
		max       int
		replies   []reply
		body      string
		status    int
		exhausted bool
		sleeps    []time.Duration
	}{
		{"retry then succeed", 4, []reply{{0, ""}, {503, "later"}, {200, "done"}}, "done", 200, false, []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}},
		{"do not retry 404", 3, []reply{{404, "missing"}}, "missing", 404, false, nil},
		{"do not retry 501", 3, []reply{{501, "unsupported"}}, "unsupported", 501, false, nil},
		{"exhausted with body", 2, []reply{{429, "busy"}, {502, "failed"}}, "failed", 502, true, []time.Duration{100 * time.Millisecond}},
		{"exhausted with transport error", 2, []reply{{504, "timeout"}, {0, ""}}, "", 0, true, []time.Duration{100 * time.Millisecond}},
		{"one attempt by default", 0, []reply{{500, "failed"}}, "failed", 500, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sleeps []time.Duration
			calls := 0
			client := &Client{
				HTTP: &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
					if req.Method != http.MethodGet || calls >= len(tc.replies) {
						t.Fatalf("unexpected request %s (#%d)", req.Method, calls+1)
					}
					resp := tc.replies[calls]
					calls++
					if resp.status == 0 {
						return nil, errors.New("transport failed")
					}
					return &http.Response{StatusCode: resp.status, Body: io.NopCloser(strings.NewReader(resp.body))}, nil
				})},
				MaxAttempts: tc.max,
				Sleep:       func(d time.Duration) { sleeps = append(sleeps, d) },
			}
			body, status, err := client.Get(context.Background(), "http://example.invalid/test")
			if (err != nil) != tc.exhausted || status != tc.status || string(body) != tc.body {
				t.Fatalf("body=%q status=%d err=%v", body, status, err)
			}
			if tc.exhausted {
				count := `(?i)\b(?:1|one|once)\b`
				if len(tc.replies) == 2 {
					count = `(?i)\b(?:2|two|twice)\b`
				}
				if !regexp.MustCompile(count).MatchString(err.Error()) {
					t.Errorf("error omits attempt count %d: %v", len(tc.replies), err)
				}
			}
			if calls != len(tc.replies) || !reflect.DeepEqual(sleeps, tc.sleeps) {
				t.Fatalf("calls=%d sleeps=%v", calls, sleeps)
			}
		})
	}
}

func TestCancellation(t *testing.T) {
	for _, canceledEarly := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())
		if canceledEarly {
			cancel()
		}
		calls := 0
		client := &Client{
			HTTP: &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				cancel()
				select {
				case <-req.Context().Done():
					return nil, req.Context().Err()
				default:
					t.Error("request did not keep caller cancellation")
					return nil, context.Canceled
				}
			})},
			MaxAttempts: 3,
			Sleep:       func(time.Duration) { t.Error("slept after cancellation") },
		}
		_, _, err := client.Get(ctx, "http://example.invalid/test")
		cancel()
		if !errors.Is(err, context.Canceled) || calls > 1 || (canceledEarly && calls != 0) || (!canceledEarly && calls != 1) {
			t.Fatalf("canceledEarly=%t calls=%d err=%v", canceledEarly, calls, err)
		}
	}
}
