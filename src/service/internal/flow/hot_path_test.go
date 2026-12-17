package flow

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/server"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

// Run with -benchtime=1000x to bound fixture setup and retained replay entries.
func BenchmarkHTTPHotPath(b *testing.B) {
	for _, path := range []string{"continuation", "review", "new-ask", "outcome", "attempt"} {
		for _, concurrency := range []int{1, 8, 32} {
			b.Run(fmt.Sprintf("%s/c%d", path, concurrency), func(b *testing.B) {
				benchHTTPHotPath(b, path, concurrency)
			})
		}
	}
}

func benchHTTPHotPath(b *testing.B, name string, concurrency int) {
	b.StopTimer()
	fixtureName := name
	if name == "outcome" || name == "attempt" {
		fixtureName = "new-ask"
	}
	row := loadCase(b, fixtureName)
	now := fixedClock
	if row.Given.NowMS != nil {
		now = func() time.Time { return time.UnixMilli(*row.Given.NowMS) }
	}
	catalogs := fixtureCatalog(b, row)
	cfg, _ := catalogs.Get(tenant)
	store := state.NewMemory(now)
	signer := receipt.New([]byte(testKey), nil)
	f := New(Deps{Catalogs: catalogs, Store: store, Now: now, Receipt: signer, Raters: raterFunc(func(context.Context, rating.Request) (contract.ClassifierRating, error) {
		if row.Given.Classifier.Rating != nil {
			return *row.Given.Classifier.Rating, nil
		}
		return contract.ClassifierRating{}, fmt.Errorf("no fixture advice")
	})}, Options{})
	h := httptest.NewServer(server.New(server.Deps{Flow: f, Now: now, Keys: server.Keys{Current: []byte(testKey)}}, server.Options{}).Handler())
	b.Cleanup(h.Close)
	client := h.Client()
	client.Transport.(*http.Transport).MaxIdleConnsPerHost = concurrency
	requests := make([]*http.Request, b.N)
	durations := make([]time.Duration, b.N)
	want := http.StatusOK
	for i := range requests {
		req := *row.Expect.Projection
		req.AttemptID = fmt.Sprintf("018bcfe5-6800-7000-8000-%012x", i)
		req.Identity.Session = new(req.AttemptID)
		if row.Given.State != nil {
			store.Put(scopeOf(req), *row.Given.State, cfg.State().ScopeTTL)
		}
		body, path := any(req), "/v1/route"
		if name != fixtureName {
			reply, err := f.Route(b.Context(), req)
			if err != nil || reply.Receipt == "" {
				b.Fatalf("prepare %s receipt: %v", name, err)
			}
			want = http.StatusNoContent
			if name == "outcome" {
				body, path = contract.Outcome{Receipt: reply.Receipt, Kind: contract.OutcomeFailure}, "/v1/outcome"
			} else {
				body, path = contract.Attempt{Receipt: reply.Receipt, ModelGroup: "route-big", ModelID: "test-deployment"}, "/v1/attempt"
			}
		}
		raw, err := json.Marshal(body)
		if err != nil {
			b.Fatal(err)
		}
		r, err := http.NewRequestWithContext(b.Context(), http.MethodPost, h.URL+path, bytes.NewReader(raw))
		if err != nil {
			b.Fatal(err)
		}
		ts := strconv.FormatInt(now().UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(testKey))
		_, _ = fmt.Fprintf(mac, "%s\nPOST\n%s\n%s", ts, path, raw) // The in-memory writer cannot fail.
		r.Header.Set("x-router-ts", ts)
		r.Header.Set("x-router-contract", "2")
		r.Header.Set("x-router-sig", hex.EncodeToString(mac.Sum(nil)))
		requests[i] = r
	}
	var index atomic.Int64
	b.StartTimer()
	var workers sync.WaitGroup
	for range concurrency {
		workers.Go(func() {
			for {
				i := int(index.Add(1)) - 1
				if i >= len(requests) {
					return
				}
				start := time.Now()
				resp, err := client.Do(requests[i])
				if err != nil {
					b.Error(err)
					return
				}
				if i == 0 && name == fixtureName && resp.StatusCode == want {
					var reply contract.RouteReply
					err = json.NewDecoder(resp.Body).Decode(&reply)
					if err == nil && reply.Reason != row.Expect.Reply.Decision.Reason {
						b.Errorf("reason = %q, want %q", reply.Reason, row.Expect.Reply.Decision.Reason)
					}
				}
				if err == nil {
					_, err = io.Copy(io.Discard, resp.Body)
				}
				_ = resp.Body.Close() // Best-effort cleanup after use.
				durations[i] = time.Since(start)
				if resp.StatusCode != want || err != nil {
					b.Errorf("HTTP status %d, want %d; read: %v", resp.StatusCode, want, err)
					return
				}
			}
		})
	}
	workers.Wait()
	elapsed := b.Elapsed()
	b.StopTimer()
	slices.Sort(durations)
	for _, p := range []int{50, 95, 99} {
		b.ReportMetric(float64(durations[(len(durations)*p+99)/100-1].Nanoseconds()), fmt.Sprintf("p%d-ns/op", p))
	}
	b.ReportMetric(float64(b.N)/elapsed.Seconds(), "req/s")
}
