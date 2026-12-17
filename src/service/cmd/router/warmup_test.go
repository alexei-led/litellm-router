package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
)

const warmupFailure = "classifier startup warm-up failed"

type warmupLogger struct {
	bytes.Buffer
	failed chan struct{}
}

func (l *warmupLogger) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(warmupFailure)) {
		select {
		case l.failed <- struct{}{}:
		default:
		}
	}
	return l.Buffer.Write(p)
}

type warmupDoer func(*http.Request) (*http.Response, error)

func (d warmupDoer) Do(r *http.Request) (*http.Response, error) { return d(r) }

func TestRunReadyWhileClassifierWarmupFails(t *testing.T) {
	const syntheticKey = "test-classifier-credential"
	t.Setenv("TYPESAFE_API_KEY", syntheticKey)
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeWarmupCatalogs(t, dir, readCatalogFixture(t, root))
	key := filepath.Join(dir, "router-key")
	if err := os.WriteFile(key, []byte("test-key-not-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	started := make(chan struct{})
	unreachable := make(chan struct{})
	fake := warmupDoer(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) != 1 {
			t.Error("extra classifier startup request")
			return nil, context.Canceled
		}
		if r.Method != http.MethodPost || r.URL.String() != "https://api.typesafe.ai/v1/systemone" || r.Header.Get("Authorization") != "Bearer "+syntheticKey {
			t.Error("startup did not use the selected classifier's normal POST and auth")
		}
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 1200*time.Millisecond {
			t.Error("startup did not use the effective classifier timeout")
		}
		close(started)
		select {
		case <-unreachable:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader(""))}, nil
	})

	ctx, cancel := context.WithCancel(t.Context())
	done, address := make(chan error, 1), make(chan string, 1)
	logs := &warmupLogger{failed: make(chan struct{}, 1)}
	var records bytes.Buffer
	cfg := config{listen: "127.0.0.1:0", catalogDir: dir, keyFile: key}
	go func() {
		done <- run(ctx, cfg, func(network, addressStr string) (net.Listener, error) {
			ln, err := (&net.ListenConfig{}).Listen(ctx, network, addressStr)
			if err == nil {
				address <- ln.Addr().String()
			}
			return ln, err
		}, &records, slog.New(slog.NewTextHandler(logs, nil)), fake)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(drainTimeout):
			t.Error("router did not shut down")
		}
	})
	var bound string
	select {
	case bound = <-address:
	case err := <-done:
		t.Fatalf("router stopped before listening: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("router did not bind")
	}
	client := &http.Client{Timeout: time.Second}
	assertReady := func() {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+bound+"/readyz", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("ready status: %d, want 200", res.StatusCode)
		}
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("classifier warm-up did not send a request")
	}
	assertReady()
	select {
	case <-logs.failed:
		t.Fatal("classifier finished before the readiness assertion")
	default:
	}
	close(unreachable)
	select {
	case <-logs.failed:
	case <-time.After(3 * time.Second):
		t.Fatal("startup failure was not logged")
	}
	assertReady()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || records.Len() != 0 || strings.Count(logs.String(), warmupFailure) != 1 || strings.Contains(logs.String(), syntheticKey) {
		t.Fatalf("startup calls = %d, record bytes = %d, expected one redacted failure log", calls.Load(), records.Len())
	}
}

func writeWarmupCatalogs(t *testing.T, dir string, data []byte) {
	t.Helper()
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{"a-ollama", testTenant, "z-second-authenticated"} {
		active := "jev"
		if tenant == "a-ollama" {
			active = "ollama"
		}
		values["classifier"] = json.RawMessage(`{"active":"` + active + `","timeoutMs":1200}`)
		raw, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, tenant+".json"), raw, 0o600); err != nil { // #nosec G703 -- The test harness supplies this fixture path.
			t.Fatal(err)
		}
	}
}
