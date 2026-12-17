package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/flow"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/server"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

const testTenant = "tenant-test"

type unavailableStore struct{ state.Store }

func (unavailableStore) Begin(context.Context, [32]byte, state.BeginInput) (state.BeginResult, error) {
	return state.BeginResult{}, state.ErrUnavailable
}

func (unavailableStore) Claim(context.Context, string, time.Duration) (bool, error) {
	return false, state.ErrUnavailable
}

func (unavailableStore) Holds(context.Context, []string) (map[string]time.Duration, error) {
	return nil, state.ErrUnavailable
}

func testCatalogDir(t *testing.T, root string) string {
	t.Helper()
	data := readCatalogFixture(t, root)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, testTenant+".json"), data, 0o600); err != nil { // #nosec G703 -- The test harness supplies this fixture path.
		t.Fatal(err)
	}
	return dir
}

func TestHTTPFixtures(t *testing.T) {
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "fixtures", "http", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no HTTP fixtures: %v", err)
	}
	logger := slog.New(slog.DiscardHandler)
	catalogs, err := loadCatalogs(testCatalogDir(t, root), logger)
	if err != nil || !catalogs.ready.Load() {
		t.Fatalf("load catalog: %v", err)
	}
	for _, path := range paths {
		name := filepath.Base(path)
		t.Run(name, func(t *testing.T) {
			v, err := fixture.Load(t.Context(), "http/"+name)
			if err != nil {
				t.Fatal(err)
			}
			c := v.(*fixture.HTTPCase)
			now := func() time.Time { return time.UnixMilli(c.NowMS) }
			var store state.Store = state.NewMemory(now)
			down := c.Redis != nil && *c.Redis == "down"
			if down {
				store = unavailableStore{store}
			}
			keys := server.Keys{Current: []byte(c.Key)}
			if c.PreviousKey != nil {
				keys.Previous = []byte(*c.PreviousKey)
			}
			f, h := wireRouter(flow.Deps{Catalogs: catalogs, Store: store, Now: now}, server.Deps{Keys: keys, Ready: catalogs.ready.Load, Logger: logger})
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := f.Close(ctx); err != nil {
					t.Error(err)
				}
			})
			var body string
			if c.Request.Body != nil {
				body = *c.Request.Body
			} else {
				body = strings.Repeat(" ", *c.Request.BodySize)
			}
			send := func() *httptest.ResponseRecorder {
				r := httptest.NewRequestWithContext(t.Context(), c.Request.Method, c.Request.Path, strings.NewReader(body))
				for k, v := range c.Request.Headers {
					r.Header.Set(k, v)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			if c.Replay != nil && *c.Replay {
				want := http.StatusOK
				if down {
					want = http.StatusServiceUnavailable
				}
				if got := send(); got.Code != want {
					t.Fatalf("first request = %d, want %d: %s", got.Code, want, got.Body)
				}
			}
			got := send()
			if got.Code != c.Expect.Status {
				t.Fatalf("status = %d, want %d: %s", got.Code, c.Expect.Status, got.Body)
			}
			if c.Expect.Error != nil {
				want := fmt.Sprintf(`{"error":%q}`, *c.Expect.Error)
				if strings.TrimSpace(got.Body.String()) != want || got.Header().Get("Content-Type") != "application/json" {
					t.Fatalf("error response = %q (%s), want %s (application/json)", got.Body, got.Header().Get("Content-Type"), want)
				}
			}
			switch got.Code {
			case http.StatusNoContent:
				if got.Body.Len() != 0 {
					t.Fatalf("204 body = %q", got.Body)
				}
			case http.StatusOK:
				checkReply(t, got.Body.Bytes(), keys)
			}
		})
	}
}

func checkReply(t *testing.T, body []byte, keys server.Keys) {
	t.Helper()
	reply, err := contract.Decode[contract.RouteReply](body)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := receipt.New(keys.Current, keys.Previous).Verify(reply.Receipt)
	if err != nil || claims.Tenant != testTenant || claims.DecisionID != reply.DecisionID {
		t.Fatalf("receipt does not bind tenant and decision: %+v, %v", claims, err)
	}
}

func TestRun(t *testing.T) {
	t.Run("timing off", func(t *testing.T) { testRun(t, false) })
	t.Run("timing on", func(t *testing.T) { testRun(t, true) })
}

func testRun(t *testing.T, timing bool) {
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	v, err := fixture.Load(t.Context(), "http/valid-signature.json")
	if err != nil {
		t.Fatal(err)
	}
	c := v.(*fixture.HTTPCase)
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte(c.Key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recordsFile := filepath.Join(t.TempDir(), "records.jsonl")
	const existing = `{"partial":`
	if err := os.WriteFile(recordsFile, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config{listen: "127.0.0.1:0", keyFile: keyFile, catalogDir: testCatalogDir(t, root), recordsFile: recordsFile}
	timingPath := filepath.Join(t.TempDir(), "timings.tsv")
	if timing {
		cfg.timingLog = timingPath
	}
	ctx, cancel := context.WithCancel(t.Context())
	addr := make(chan string, 1)
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = run(ctx, cfg, func(network, address string) (net.Listener, error) {
			ln, err := (&net.ListenConfig{}).Listen(ctx, network, address)
			if err == nil {
				addr <- ln.Addr().String()
			}
			return ln, err
		}, io.Discard, slog.New(slog.DiscardHandler), nil)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
			if runErr != nil {
				t.Error(runErr)
			}
		case <-time.After(3*drainTimeout + time.Second):
			t.Error("router did not stop")
		}
	})
	var address string
	select {
	case address = <-addr:
	case <-done:
		t.Fatalf("run stopped before listening: %v", runErr)
	case <-time.After(5 * time.Second):
		t.Fatal("router did not start listening")
	}
	path, body := c.Request.Path, *c.Request.Body
	requestCtx, cancelRequest := context.WithTimeout(ctx, 5*time.Second)
	defer cancelRequest()
	r, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "http://"+address+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	ts := fmt.Sprint(time.Now().UnixMilli())
	mac := hmac.New(sha256.New, []byte(c.Key))
	_, _ = fmt.Fprintf(mac, "%s\nPOST\n%s\n%s", ts, path, body) // The in-memory writer cannot fail.
	r.Header.Set("x-router-ts", ts)
	r.Header.Set("x-router-contract", "2")
	r.Header.Set("x-router-sig", hex.EncodeToString(mac.Sum(nil)))
	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close() // Best-effort cleanup after use.
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("route = %d %q, err=%v", resp.StatusCode, data, err)
	}
	checkReply(t, data, server.Keys{Current: []byte(c.Key)})

	r, err = http.NewRequestWithContext(requestCtx, http.MethodGet, "http://"+address+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	data, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close() // Best-effort cleanup after use.
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("metrics = %d, err=%v", resp.StatusCode, err)
	}
	for _, want := range []string{
		"\nrouter_records_enqueued_total 1\n", "\nrouter_records_written_total ",
		"\nrouter_records_dropped_total 0\n", "\nrouter_records_sink_errors_total 0\n",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("missing metric %q in %s", want, data)
		}
	}
	cancel()
	select {
	case <-done:
		data, err := os.ReadFile(recordsFile) // #nosec G304 -- The test harness supplies this fixture path.
		if err != nil {
			t.Fatal(err)
		}
		appended, ok := strings.CutPrefix(string(data), existing+"\n")
		if !ok || !json.Valid([]byte(appended)) || !strings.Contains(appended, testTenant) {
			t.Fatal("decision record was not appended on its own line and flushed")
		}
		trace, err := os.ReadFile(timingPath) // #nosec G304 -- The test harness supplies this fixture path.
		if timing && (err != nil || strings.Count(string(trace), "\n") != 1 || !strings.HasPrefix(string(trace), "route_arrival\t")) {
			t.Fatalf("timing log = %q, err=%v", trace, err)
		}
		if !timing && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("disabled timing log: %v", err)
		}
	case <-time.After(3*drainTimeout + time.Second):
		t.Fatal("router did not stop after cancellation")
	}
}

func TestRunRejectsNonLoopback(t *testing.T) {
	for _, address := range []string{":8787", "0.0.0.0:8787", "localhost:8787", "[::1]:8787"} {
		t.Run(address, func(t *testing.T) {
			err := run(t.Context(), config{listen: address}, nil, nil, nil, nil)
			if err == nil || !strings.Contains(err.Error(), "--listen") {
				t.Fatalf("want listen validation error, got %v", err)
			}
		})
	}
}
