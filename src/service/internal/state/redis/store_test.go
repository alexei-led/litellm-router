package redis

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	client "github.com/redis/go-redis/v9"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	"github.com/alexei-led/litellm-model-router/service/internal/state/statetest"
)

func connect(t testing.TB) *client.Client {
	t.Helper()
	raw := os.Getenv("REDIS_URL")
	if raw == "" {
		if os.Getenv("CI") == "true" {
			t.Fatal("REDIS_URL is required in CI")
		}
		t.Skip("REDIS_URL is unset; set it to the local Docker Redis DB 15")
	}
	opts, err := client.ParseURL(raw)
	if err != nil {
		t.Fatal("invalid REDIS_URL")
	}
	host, _, err := net.SplitHostPort(opts.Addr)
	if err != nil || host != "localhost" && !net.ParseIP(host).IsLoopback() || opts.DB != 15 {
		t.Fatal("REDIS_URL must point to loopback Redis DB 15")
	}
	opts.ContextTimeoutEnabled, opts.MaxRetries = true, -1
	c := client.NewClient(opts)
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := c.Ping(t.Context()).Err(); err != nil {
		t.Fatal(err)
	}
	return c
}

// Each scenario gets distinct physical keys without flushing or inspecting anyone else's keys.
type namespace struct {
	state.Store
	prefix string
}

func (n namespace) scope(k [32]byte) [32]byte {
	return sha256.Sum256(append([]byte(n.prefix), k[:]...))
}
func (n namespace) Begin(ctx context.Context, k [32]byte, in state.BeginInput) (state.BeginResult, error) {
	return n.Store.Begin(ctx, n.scope(k), in)
}
func (n namespace) Commit(ctx context.Context, k [32]byte, in state.CommitInput) (state.CommitResult, error) {
	return n.Store.Commit(ctx, n.scope(k), in)
}
func (n namespace) Rate(ctx context.Context, k [32]byte, in state.RateInput) (state.RateResult, error) {
	return n.Store.Rate(ctx, n.scope(k), in)
}
func (n namespace) Settle(ctx context.Context, k [32]byte, in state.SettleInput) (state.SettleResult, error) {
	return n.Store.Settle(ctx, n.scope(k), in)
}
func (n namespace) Read(ctx context.Context, k [32]byte) (state.Record, bool, error) {
	return n.Store.Read(ctx, n.scope(k))
}
func (n namespace) Claim(ctx context.Context, k string, ttl time.Duration) (bool, error) {
	return n.Store.Claim(ctx, n.prefix+k, ttl)
}
func (n namespace) SetHold(ctx context.Context, k string, ttl time.Duration) error {
	return n.Store.SetHold(ctx, n.prefix+k, ttl)
}
func (n namespace) Holds(ctx context.Context, keys []string) (map[string]time.Duration, error) {
	prefixed := make([]string, len(keys))
	for i, k := range keys {
		prefixed[i] = n.prefix + k
	}
	got, err := n.Store.Holds(ctx, prefixed)
	if err != nil {
		return nil, err
	}
	result := make(map[string]time.Duration, len(got))
	for k, v := range got {
		result[k[len(n.prefix):]] = v
	}
	return result, nil
}

func TestRedisConformance(t *testing.T) {
	c := connect(t)
	statetest.Run(t, func(t *testing.T, _ func() time.Time) state.Store { return namespace{New(c), rand.Text() + ":"} })
}

func beginInput(i int) state.BeginInput {
	return state.BeginInput{AttemptID: fmt.Sprintf("018bcfe5-6800-7000-8000-%012d", i), Lineage: contract.Lineage{C: 1, H: fmt.Sprintf("%064x", 1)}, ScopeTTL: time.Minute, PendingTTL: time.Minute, LeaseTTL: time.Second, AliasDefault: contract.Pending{M: "model", E: "none", D: "domain"}}
}

func must[T any](t *testing.T, v T, err error) T {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCASContention(t *testing.T) {
	c := connect(t)
	s := New(c)
	k := sha256.Sum256([]byte(rand.Text()))
	const workers = 8
	start := make(chan struct{})
	versions := make(chan uint64, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			<-start
			r, err := s.Begin(t.Context(), k, beginInput(i))
			if err != nil {
				if !errors.Is(err, state.ErrUnavailable) || err.Error() != "unavailable: CAS conflict after three attempts" {
					t.Error(err)
				}
				return
			}
			versions <- r.Ver
		})
	}
	close(start)
	wg.Wait()
	close(versions)
	var got []uint64
	for v := range versions {
		got = append(got, v)
	}
	slices.Sort(got)
	for i, v := range got {
		if v != uint64(i+1) {
			t.Fatalf("versions not consecutive: %v", got)
		}
	}
	r, ok, err := s.Read(t.Context(), k)
	if err != nil || !ok || *r.Ver != uint64(len(got)) || *r.N != *r.Ver {
		t.Fatalf("unexpected stored request count/version; got versions %v, found %t, err %v", got, ok, err)
	}
}

func TestCASReappliesAndStops(t *testing.T) {
	c := connect(t)
	for _, conflicts := range []int{1, 3} {
		t.Run(fmt.Sprint(conflicts), func(t *testing.T) {
			ctx := t.Context()
			k := sha256.Sum256([]byte(rand.Text()))
			s, rival := New(c), New(c)
			calls := 0
			s.beforeCAS = func() {
				calls++
				if calls <= conflicts {
					_, err := rival.Begin(ctx, k, beginInput(calls))
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			got, err := s.Begin(ctx, k, beginInput(9))
			if conflicts == 1 {
				if err != nil || got.Ver != 2 || got.Seq != 2 || calls != 2 {
					t.Fatalf("creation race: got version %d, seq %d after %d attempts: %v", got.Ver, got.Seq, calls, err)
				}
			} else {
				if !errors.Is(err, state.ErrUnavailable) || calls != 3 {
					t.Fatalf("bounded conflicts: %d attempts: %v", calls, err)
				}
				r, ok, err := s.Read(ctx, k)
				if err != nil || !ok || *r.Ver != 3 || *r.N != 3 {
					t.Fatalf("loser wrote after conflicts: found %t, err %v", ok, err)
				}
				if _, ok := r.Pend[beginInput(9).AttemptID]; ok {
					t.Fatal("losing attempt was persisted")
				}
			}
		})
	}
}

func TestAutoCommitCASLosesToSettlement(t *testing.T) {
	c := connect(t)
	ctx := t.Context()
	s, rival := New(c), New(c)
	k := sha256.Sum256([]byte(rand.Text()))
	ask := beginInput(1)
	ask.Engine, ask.NewAsk = contract.RolloutAuto, true
	b, err := s.Begin(ctx, k, ask)
	b = must(t, b, err)
	p := ask.AliasDefault
	p.A = &contract.AutoPending{N: &b.Seq, Demand: new(uint8(2)), Headroom: new(false), DemandCause: new(contract.DemandClassifier)}
	res, err := s.Commit(ctx, k, state.CommitInput{AttemptID: ask.AttemptID, Ver: b.Ver, Point: b.Reason, Pending: p, PendingTTL: ask.PendingTTL, ScopeTTL: ask.ScopeTTL, Auto: &state.AutoCommitInput{}})
	if must(t, res, err).Conflict {
		t.Fatal("initial Auto commit conflicted")
	}
	pin := ask
	pin.AttemptID = beginInput(2).AttemptID
	pin.Lineage.C = 2
	pin.PrefixHash = func(int) (string, bool) { return ask.Lineage.H, true }
	pin.Auto.ExplicitTierPin = new(contract.TierHigh)
	b, err = s.Begin(ctx, k, pin)
	b = must(t, b, err)
	calls := 0
	s.beforeCAS = func() {
		calls++
		applied, err := rival.Settle(ctx, k, state.SettleInput{AttemptID: ask.AttemptID, Kind: contract.OutcomeSuccess, ScopeTTL: ask.ScopeTTL, Served: &state.ServedRoute{Model: p.M, Domain: p.D}})
		if !must(t, applied, err).Applied {
			t.Fatal("interleaved settlement did not apply")
		}
	}
	res, err = s.Commit(ctx, k, state.CommitInput{AttemptID: pin.AttemptID, Ver: b.Ver, Point: b.Reason, Pending: pin.AliasDefault, PendingTTL: pin.PendingTTL, ScopeTTL: pin.ScopeTTL, Auto: &state.AutoCommitInput{Temporary: &contract.AutoTemporary{Tier: contract.TierHigh}}})
	if !must(t, res, err).Conflict || calls != 1 {
		t.Fatalf("competing commit did not encounter the forced conflict: result=%+v calls=%d", res, calls)
	}
	r, found, err := s.Read(ctx, k)
	if err != nil || !found || *r.Ver != b.Ver+1 || *r.Auto.Demand != 2 || *r.Auto.Seq != 1 || r.Auto.Tmp.Value != nil || len(r.Pend) != 0 {
		t.Fatalf("settlement lost or losing override persisted: record=%+v found=%t err=%v", r, found, err)
	}
}

func TestCASReappliesAfterScopeRecreation(t *testing.T) {
	c := connect(t)
	ctx := t.Context()
	s, rival := New(c), New(c)
	scope := sha256.Sum256([]byte(rand.Text()))
	original, err := rival.Begin(ctx, scope, beginInput(1))
	if must(t, original, err).Ver != 1 {
		t.Fatal("initial version must be 1")
	}
	replacement := beginInput(2)
	replacement.Lineage.H = fmt.Sprintf("%064x", 2)
	replacement.ScopeTTL = 2 * time.Minute
	s.beforeCAS = func() {
		s.beforeCAS = nil
		deleted, err := c.Del(ctx, state.ScopeKey(scope)).Result()
		if must(t, deleted, err) != 1 {
			t.Fatal("original scope was not deleted")
		}
		created, err := rival.Begin(ctx, scope, replacement)
		if must(t, created, err).Ver != original.Ver {
			t.Fatal("recreated scope did not reuse the original version")
		}
	}
	in := beginInput(3)
	got, err := s.Begin(ctx, scope, in)
	got = must(t, got, err)
	if got.Reason != contract.ReasonLineageReset || got.Ver != 2 || !got.AcquiredLease {
		t.Fatalf("begin did not reapply against the recreated scope: reason=%s version=%d lease=%t", got.Reason, got.Ver, got.AcquiredLease)
	}
	r, found, err := s.Read(ctx, scope)
	if err != nil || !found || *r.Ver != 2 || r.Lease == nil || r.Lease.A != in.AttemptID || len(r.Pend) != 0 {
		t.Fatalf("recreated scope was not reset and re-leased: found=%t, record=%+v, err=%v", found, r, err)
	}
}

func TestScopeTTLAndServerTime(t *testing.T) {
	c := connect(t)
	ctx := t.Context()
	s := New(c)
	k := sha256.Sum256([]byte(rand.Text()))
	key := state.ScopeKey(k)
	in := beginInput(1)
	in.ScopeTTL = 120 * time.Millisecond
	in.NewAsk = true
	before, err := c.Time(ctx).Result()
	before = must(t, before, err)
	got, err := s.Begin(ctx, k, in)
	got = must(t, got, err)
	after, err := c.Time(ctx).Result()
	after = must(t, after, err)
	exp := got.Record.Lease.Exp
	if exp < uint64(before.Add(in.LeaseTTL).UnixMilli()) || exp > uint64(after.Add(in.LeaseTTL).UnixMilli()) {
		t.Fatalf("lease expiry %d outside Redis TIME bounds", exp)
	}
	ttl, err := c.PTTL(ctx, key).Result()
	ttl = must(t, ttl, err)
	if ttl <= 0 || ttl > in.ScopeTTL {
		t.Fatalf("scope TTL = %v", ttl)
	}
	deadline, err := c.PExpireTime(ctx, key).Result()
	deadline = must(t, deadline, err)
	if _, found, err := s.Read(ctx, k); err != nil || !found {
		t.Fatalf("read: found=%t: %v", found, err)
	}
	stale, err := s.Rate(ctx, k, state.RateInput{AttemptID: beginInput(2).AttemptID, ScopeTTL: time.Hour})
	if err != nil || !stale.Stale {
		t.Fatalf("rate: %+v %v", stale, err)
	}
	nextDeadline, err := c.PExpireTime(ctx, key).Result()
	if must(t, nextDeadline, err) != deadline {
		t.Fatal("read or no-op refreshed TTL")
	}
	time.Sleep(in.ScopeTTL)
	if _, found, err := s.Read(ctx, k); err != nil || found {
		t.Fatalf("expired scope: found=%t: %v", found, err)
	}
}

func TestRejectedStorageAndCancellation(t *testing.T) {
	c := connect(t)
	s := New(c)
	ctx := t.Context()
	for _, fields := range []map[string]any{{"ver": "oops"}, {"ver": "1", "rd": "2"}, {"ver": "1", "lease": "{}"}, {"n": "1"}} {
		k := sha256.Sum256([]byte(rand.Text()))
		key := state.ScopeKey(k)
		if err := c.HSet(ctx, key, fields).Err(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := c.Del(context.WithoutCancel(ctx), key).Err(); err != nil {
				t.Error(err)
			}
		})
		if _, err := s.Begin(ctx, k, beginInput(1)); !errors.Is(err, state.ErrUnavailable) {
			t.Fatalf("malformed record accepted: %v", err)
		}
	}
	k := sha256.Sum256([]byte(rand.Text()))
	canceled, cancel := context.WithCancel(ctx)
	s.beforeCAS = cancel
	if _, err := s.Begin(canceled, k, beginInput(1)); !errors.Is(err, state.ErrUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled CAS: %v", err)
	}
	if _, ok, err := s.Read(ctx, k); ok || err != nil {
		t.Fatalf("canceled CAS wrote: %t %v", ok, err)
	}
}

func TestHoldExpiry(t *testing.T) {
	c := connect(t)
	s := New(c)
	ctx := t.Context()
	tenant := rand.Text()
	model, account := state.ModelHoldKey(tenant, "same"), state.AccountHoldKey(tenant, "same")
	keys := []string{model, account, state.ModelHoldKey(tenant, "missing")}
	const short = 100 * time.Millisecond
	for i, ttl := range []time.Duration{short, time.Minute} {
		if err := s.SetHold(ctx, keys[i], ttl); err != nil {
			t.Fatal(err)
		}
	}
	holds, err := s.Holds(ctx, keys)
	holds = must(t, holds, err)
	if len(holds) != 2 || holds[model] <= 0 || holds[model] > short || holds[account] <= short {
		t.Fatalf("unexpected holds %v", holds)
	}
	time.Sleep(short)
	holds, err = s.Holds(ctx, keys)
	holds = must(t, holds, err)
	if len(holds) != 1 || holds[account] <= 0 {
		t.Fatalf("unexpected holds after expiry %v", holds)
	}
}

func TestRedisErrorsPreserveData(t *testing.T) {
	c := connect(t)
	s := New(c)
	ctx := t.Context()
	k := sha256.Sum256([]byte(rand.Text()))
	key := state.ScopeKey(k)
	if err := c.Set(ctx, key, "not-a-hash", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Read(ctx, k); !errors.Is(err, state.ErrUnavailable) || !client.HasErrorPrefix(err, "WRONGTYPE") {
		t.Fatalf("wrong Redis type: %v", err)
	}
	value, err := c.Get(ctx, key).Result()
	if must(t, value, err) != "not-a-hash" {
		t.Fatal("read changed the wrong-type key")
	}

	k = sha256.Sum256([]byte(rand.Text()))
	in := beginInput(1)
	in.ScopeTTL = time.Microsecond
	if _, err := s.Begin(ctx, k, in); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("sub-millisecond scope TTL: %v", err)
	}
	if _, found, err := s.Read(ctx, k); found || err != nil {
		t.Fatalf("invalid TTL wrote scope: %t %v", found, err)
	}

	hold := state.ModelHoldKey(rand.Text(), "model")
	if err := s.SetHold(ctx, hold, 0); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("zero hold TTL: %v", err)
	}
	if holds, err := s.Holds(ctx, []string{hold}); len(holds) != 0 || err != nil {
		t.Fatalf("invalid TTL wrote hold: %v %v", holds, err)
	}
	deadline, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	if err := s.SetHold(deadline, hold, time.Minute); !errors.Is(err, state.ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired deadline: %v", err)
	}
	if _, err := s.Holds(deadline, nil); !errors.Is(err, state.ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("empty hold lookup ignored expired deadline: %v", err)
	}
	if holds, err := s.Holds(ctx, []string{hold}); len(holds) != 0 || err != nil {
		t.Fatalf("expired deadline wrote hold: %v %v", holds, err)
	}
}

func TestBeginLatency(t *testing.T) {
	c := connect(t)
	if raceEnabled {
		t.Skip("latency gate runs separately without race instrumentation")
	}
	s := New(c)
	ctx := t.Context()
	prefix := rand.Text()
	var scopes [1024][32]byte
	for i := range scopes {
		scopes[i] = sha256.Sum256(fmt.Appendf(nil, "%s:%d", prefix, i))
	}
	latencies := make([]time.Duration, 10000)
	for i := range latencies {
		in := beginInput(i)
		start := time.Now()
		_, err := s.Begin(ctx, scopes[i%len(scopes)], in)
		latencies[i] = time.Since(start)
		if err != nil {
			t.Fatalf("begin %d: %v", i, err)
		}
	}
	slices.Sort(latencies)
	p50, p99, max := latencies[4999], latencies[9899], latencies[9999]
	t.Logf("Begin latency over %d calls: p50=%v p99=%v max=%v", len(latencies), p50, p99, max)
	if p99 >= 3*time.Millisecond {
		t.Fatalf("Begin p99 %v must be under 3 ms", p99)
	}
}

func BenchmarkRedisBegin(b *testing.B) {
	store := New(connect(b))
	scope := sha256.Sum256([]byte(rand.Text()))
	durations := make([]time.Duration, b.N)
	b.ResetTimer()
	for i := range b.N {
		in := beginInput(i)
		start := time.Now()
		_, err := store.Begin(b.Context(), scope, in)
		durations[i] = time.Since(start)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	slices.Sort(durations)
	b.ReportMetric(float64(durations[(len(durations)*99+99)/100-1].Nanoseconds()), "p99-ns/op")
}
