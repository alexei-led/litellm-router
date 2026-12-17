package main

import (
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
)

func TestLoadDeniedPairs(t *testing.T) {
	t.Parallel()
	if pairs, err := loadDeniedPairs("", nil); err != nil || len(pairs) != 0 {
		t.Fatalf("unset pairs = %v, %v; want no pairs", pairs, err)
	}
	for _, tc := range []struct {
		name string
		body string
		want []policy.ProviderPair
		bad  bool
	}{
		{name: "empty", body: `[]`},
		{name: "valid", body: `[{"from":"mock-a","to":"mock-b"}]`, want: []policy.ProviderPair{{From: "mock-a", To: "mock-b"}}},
		{name: "duplicate pair", body: `[{"from":"mock-a","to":"mock-b"},{"from":"mock-a","to":"mock-b"}]`, bad: true},
		{name: "unknown provider", body: `[{"from":"mock-a","to":"missing"}]`, bad: true},
		{name: "malformed", body: `[{`, bad: true},
		{name: "missing destination", body: `[{"from":"mock-a"}]`, bad: true},
		{name: "duplicate member", body: `[{"from":"mock-a","from":"mock-b","to":"mock-a"}]`, bad: true},
		{name: "unknown field", body: `[{"from":"mock-a","to":"mock-b","extra":true}]`, bad: true},
		{name: "null", body: `null`, bad: true},
		{name: "trailing value", body: `[] []`, bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pairs.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			pairs, err := loadDeniedPairs(path, map[contract.CatalogName]bool{"mock-a": true, "mock-b": true})
			if (err != nil) != tc.bad || !slices.Equal(pairs, tc.want) {
				t.Fatalf("pairs = %v, %v; want %v (bad = %t)", pairs, err, tc.want, tc.bad)
			}
		})
	}
}

func TestRunRefusesMissingDeniedPairsFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config{listen: "127.0.0.1:0", keyFile: filepath.Join(dir, "key"), catalogDir: dir, deniedPairsFile: filepath.Join(dir, "missing.json")}
	if err := os.WriteFile(cfg.keyFile, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(t.Context(), cfg, func(string, string) (net.Listener, error) {
		t.Fatal("attempted to listen with invalid denied-pair configuration")
		return nil, nil
	}, io.Discard, slog.New(slog.DiscardHandler), nil)
	if err == nil || !strings.HasPrefix(err.Error(), "--denied-pairs:") {
		t.Fatalf("run error = %v, want --denied-pairs error", err)
	}
}
