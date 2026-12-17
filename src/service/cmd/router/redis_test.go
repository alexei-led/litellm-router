package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	redisstore "github.com/alexei-led/litellm-model-router/service/internal/state/redis"
)

func TestRedisConfig(t *testing.T) {
	if c, err := newRedisClient(config{}); c != nil || err != nil {
		t.Fatal("default should select memory state")
	}
	const addr = "localhost:6379"
	for _, tc := range []struct {
		name string
		cfg  config
		want string
	}{
		{"missing address", config{redisTLS: true}, "--redis-addr is required"},
		{"URL", config{redisAddr: "redis://user:fixture@localhost:6379"}, "host:port"}, // #nosec G101 -- Synthetic URL to check validation and redaction.
		{"missing port", config{redisAddr: "localhost:"}, "host:port"},
		{"multiple standalone addresses", config{redisAddr: addr + "," + addr}, "require --redis-cluster"},
		{"empty cluster seed", config{redisAddr: addr + ",", redisCluster: true}, "host:port"},
		{"username only", config{redisAddr: addr, redisUserFile: "router"}, "requires --redis-password-file"},
		{"TLS name only", config{redisAddr: addr, redisTLSServerName: "redis.example"}, "requires --redis-tls"},
		{"missing password file", config{redisAddr: addr, redisPasswordFile: filepath.Join(t.TempDir(), "missing")}, "--redis-password-file"},
		{"empty password file", config{redisAddr: addr, redisPasswordFile: redisFixtureFile(t, "\n")}, "--redis-password-file"},
		{"malformed CA", config{redisAddr: addr, redisTLSCA: redisFixtureFile(t, "not PEM")}, "no PEM certificates"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if c, err := newRedisClient(tc.cfg); c != nil || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "fixture@") {
				t.Fatalf("expected redacted configuration error containing %q", tc.want)
			}
		})
	}
}

func TestRedisUnreachable(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	s := redisstore.New(testRedisClient(t, config{redisAddr: addr}))
	if _, _, err := s.Read(t.Context(), [32]byte{}); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("Read error = %v, want unavailable", err)
	}
}

// Run against a disposable TLS-only fixture. Set passwords fixture-default and
// fixture-router on the default and router ACL users, respectively. Permit
// SCRIPT LOAD and EVALSHA but not EVAL. The certificate must cover redis.test.
func TestRedisTLSAuthIntegration(t *testing.T) {
	addr := localRedisFixture(t, "REDIS_TEST_TLS_ADDR")
	cfg := config{
		redisAddr: addr, redisTLSCA: os.Getenv("REDIS_TEST_TLS_CA"), redisTLSServerName: "redis.test",
	}
	if cfg.redisTLSCA == "" {
		t.Fatal("REDIS_TEST_TLS_CA is required for the TLS fixture")
	}
	for _, user := range []string{"default", "router"} {
		if user != "default" {
			cfg.redisUserFile = redisFixtureFile(t, user+"\n")
		}
		cfg.redisPasswordFile = redisFixtureFile(t, "fixture-"+user+"\n")
		client := testRedisClient(t, cfg)
		if err := client.Eval(t.Context(), "return 1", nil).Err(); !redis.HasErrorPrefix(err, "NOPERM") {
			t.Fatalf("standalone fixture must deny EVAL, got %v", err)
		}
		checkRedisScope(t, redisstore.New(client))
	}
	wrong := cfg
	wrong.redisUserFile = "" // The router password is wrong for the default user.
	s := redisstore.New(testRedisClient(t, wrong))
	if _, _, err := s.Read(t.Context(), [32]byte{}); !errors.Is(err, state.ErrUnavailable) || !redis.HasErrorPrefix(err, "WRONGPASS") {
		t.Fatalf("Read error = %v, want unavailable due to WRONGPASS", err)
	}
	_, wrongCA := testRedisCert(t)
	wrong = cfg
	wrong.redisTLSCA = wrongCA
	s = redisstore.New(testRedisClient(t, wrong))
	var unknownCA x509.UnknownAuthorityError
	if _, _, err := s.Read(t.Context(), [32]byte{}); !errors.Is(err, state.ErrUnavailable) || !errors.As(err, &unknownCA) {
		t.Fatalf("Read error = %v, want unavailable due to untrusted certificate", err)
	}
	wrong = cfg
	wrong.redisTLSServerName = "wrong.test"
	s = redisstore.New(testRedisClient(t, wrong))
	var wrongName x509.HostnameError
	if _, _, err := s.Read(t.Context(), [32]byte{}); !errors.Is(err, state.ErrUnavailable) || !errors.As(err, &wrongName) {
		t.Fatalf("Read error = %v, want unavailable due to certificate name mismatch", err)
	}
}

// Run against a disposable Redis Cluster with three primaries and all slots assigned.
func TestRedisClusterIntegration(t *testing.T) {
	addr := localRedisFixture(t, "REDIS_TEST_CLUSTER_ADDR")
	opts, err := redisOptions(config{redisAddr: addr, redisCluster: true})
	if err != nil {
		t.Fatal(err)
	}
	if opts.MaxRedirects != -1 || opts.MaxRetries != -1 {
		t.Fatal("cluster and node clients must not retry ambiguous writes")
	}
	opts.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return nil, errors.New("cluster fixture nodes must be loopback IPs")
		}
		return (&net.Dialer{Timeout: storeTimeout}).DialContext(ctx, network, addr)
	}
	client := redis.NewClusterClient(opts.Cluster())
	t.Cleanup(func() { _ = client.Close() })
	s := redisstore.New(client)
	checkRedisScope(t, s)
	prefix := "rr:h:" + rand.Text() + ":m:"
	// These tags fall in different thirds of the cluster slot space.
	keys := []string{prefix + "{a}", prefix + "{b}", prefix + "{c}"}
	for _, key := range keys[:2] {
		if err := s.SetHold(t.Context(), key, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Holds(t.Context(), keys)
	if err != nil || len(got) != 2 || got[keys[0]] <= 0 || got[keys[1]] <= 0 {
		t.Fatalf("cross-shard Holds = %v, %v", got, err)
	}
	claim := state.EventKey(rand.Text())
	for _, want := range []bool{true, false} {
		if got, err := s.Claim(t.Context(), claim, time.Minute); err != nil || got != want {
			t.Fatalf("Claim = %v, %v; want %v, nil", got, err, want)
		}
	}
}

func checkRedisScope(t *testing.T, s *redisstore.Store) {
	t.Helper()
	key := sha256.Sum256([]byte(rand.Text()))
	in := state.BeginInput{
		AttemptID: "018bcfe5-6800-7000-8000-000000000001", Lineage: contract.Lineage{C: 1, H: strings.Repeat("0", 64)},
		ScopeTTL: time.Minute, PendingTTL: time.Minute, LeaseTTL: time.Second,
		AliasDefault: contract.Pending{M: "model", E: "none", D: "domain"},
	}
	if _, err := s.Begin(t.Context(), key, in); err != nil {
		t.Fatal(err)
	}
	if record, found, err := s.Read(t.Context(), key); err != nil || !found || record.Ver == nil || *record.Ver != 1 {
		t.Fatalf("Read: found=%v version=%v error=%v", found, record.Ver, err)
	}
}

func localRedisFixture(t *testing.T, env string) string {
	t.Helper()
	addr := os.Getenv(env)
	if addr == "" {
		t.Skipf("set %s to run against a disposable loopback Redis fixture", env)
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		t.Fatalf("%s must name a loopback IP address and port", env)
	}
	return addr
}

func testRedisClient(t *testing.T, cfg config) redis.UniversalClient {
	t.Helper()
	c, err := newRedisClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

func redisFixtureFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
