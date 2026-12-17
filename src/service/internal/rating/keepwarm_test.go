package rating

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestKeepWarmAfterIdle(t *testing.T) {
	for _, api := range []string{systemOneAPI, ollamaAPI} {
		t.Run(api, func(t *testing.T) {
			response := valid
			if api == ollamaAPI {
				response = data(t, "ollama-route-response")
			}
			now := time.Now()
			var sent []string
			status := http.StatusOK
			c := newClient(t, config(api), doFunc(func(req *http.Request) (*http.Response, error) {
				var body json.RawMessage
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				sent = append(sent, string(body))
				return reply(status, response), nil
			}), func() time.Time { return now })
			check := func(wantCalls int, wantErr bool) {
				t.Helper()
				err := KeepWarmIfIdle(t.Context(), c, 1200)
				if (err != nil) != wantErr || len(sent) != wantCalls {
					t.Fatalf("warm-up error=%v, requests=%d; want error=%t, requests=%d", err, len(sent), wantErr, wantCalls)
				}
			}
			check(0, false)
			if _, err := c.Rate(t.Context(), Request{CurrentRequest: "synthetic user turn"}); err != nil {
				t.Fatal(err)
			}
			now = now.Add(59 * time.Second)
			check(1, false)
			now = now.Add(time.Second)
			check(2, false)
			if !strings.Contains(sent[1], "Router startup check.") || strings.Contains(sent[1], "synthetic user turn") {
				t.Fatal("idle probe must contain only synthetic text")
			}
			if api == ollamaAPI && (strings.Contains(sent[0], `"keep_alive"`) || !strings.Contains(sent[1], `"keep_alive":"2m"`)) {
				t.Fatal("explicit residency must apply only to the synthetic probe")
			}
			check(2, false)
			now = now.Add(time.Minute)
			status = http.StatusServiceUnavailable
			check(3, true) // Synthetic failures never retry.
			check(3, false)
		})
	}
}

func TestKeepWarmExpiresWithoutRealUse(t *testing.T) {
	now := time.Now()
	calls := 0
	c := newClient(t, config(systemOneAPI), doFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return reply(http.StatusOK, valid), nil
	}), func() time.Time { return now })
	ask := func() {
		t.Helper()
		if _, err := c.Rate(t.Context(), Request{CurrentRequest: "synthetic user turn"}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want int) {
		t.Helper()
		if err := KeepWarmIfIdle(t.Context(), c, 1200); err != nil || calls != want {
			t.Fatalf("requests=%d, want %d; probe error=%v", calls, want, err)
		}
	}
	ask()
	for minute := 1; minute <= 30; minute++ {
		now = now.Add(time.Minute)
		check(1 + minute)
	}
	now = now.Add(time.Minute)
	check(31) // A probe one minute ago cannot renew the real-use window.
	now = now.Add(time.Hour)
	check(31)
	ask()
	check(32) // The new rating makes the client eligible again, but not idle yet.
	now = now.Add(time.Minute)
	check(33)

	// A real ask also renews a window that has not expired yet.
	now = now.Add(24 * time.Minute)
	ask()
	now = now.Add(30 * time.Minute)
	check(35)
	now = now.Add(time.Minute)
	check(35)
}

func TestKeepWarmRequiresRealUseAfterStartup(t *testing.T) {
	now := time.Now()
	calls := 0
	c := newClient(t, config(systemOneAPI), doFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return reply(http.StatusOK, valid), nil
	}), func() time.Time { return now })
	if err := Warmup(t.Context(), c, 1200); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := KeepWarmIfIdle(t.Context(), c, 1200); err != nil || calls != 1 {
		t.Fatalf("startup must not enable idle probing: error=%v, requests=%d", err, calls)
	}
}

func TestKeepWarmRequiresSuccessfulCall(t *testing.T) {
	now := time.Now()
	calls := 0
	c := newClient(t, config(systemOneAPI), doFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return reply(http.StatusUnauthorized, ""), nil
	}), func() time.Time { return now })
	if _, err := c.Rate(t.Context(), Request{}); err == nil {
		t.Fatal("unauthorized classifier call succeeded")
	}
	now = now.Add(time.Minute)
	if err := KeepWarmIfIdle(t.Context(), c, 1200); err != nil || calls != 1 {
		t.Fatalf("warm-up after failed first call: error=%v, requests=%d", err, calls)
	}
}

func TestKeepWarmSkipsInFlight(t *testing.T) {
	now := time.Now()
	entered, release := make(chan struct{}), make(chan struct{})
	calls := 0
	c := newClient(t, config(systemOneAPI), doFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 2 {
			close(entered)
			<-release
		}
		return reply(http.StatusOK, valid), nil
	}), func() time.Time { return now })
	if _, err := c.Rate(t.Context(), Request{}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	done := make(chan error, 1)
	go func() { _, err := c.Rate(t.Context(), Request{}); done <- err }()
	<-entered
	err := KeepWarmIfIdle(t.Context(), c, 1200)
	got := calls
	close(release)
	if err != nil || got != 2 {
		t.Fatalf("warm-up error=%v, requests=%d", err, got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
