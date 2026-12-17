package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/flow"
	"github.com/alexei-led/litellm-model-router/service/internal/server"
)

func readCatalogFixture(t *testing.T, root string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "fixtures", "catalog.json")) // #nosec G304 -- The test harness supplies this fixture path.
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestLiveClassifierWarning(t *testing.T) {
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data := readCatalogFixture(t, root)
	for _, tc := range []struct {
		name, state, active string
		warn                bool
	}{
		{"live inactive", "live", "null", true},
		{"live active", "live", `"ollama"`, false},
		{"shadow inactive", "shadow", "null", false},
		{"off inactive", "off", "null", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := bytes.Replace(data, []byte(`"state": "live"`), []byte(`"state": "`+tc.state+`"`), 1)
			cfg = append(bytes.TrimSuffix(bytes.TrimSpace(cfg), []byte("}")), []byte(`,"classifier":{"active":`+tc.active+`}}`)...)
			if err := os.WriteFile(filepath.Join(dir, "fixture.json"), cfg, 0o600); err != nil { // #nosec G703 -- The test harness supplies this fixture path.
				t.Fatal(err)
			}
			var logs bytes.Buffer
			loaded, err := loadCatalogs(dir, slog.New(slog.NewTextHandler(&logs, nil)))
			if err != nil || !loaded.ready.Load() {
				t.Fatalf("fixture failed to load: %v, %s", err, logs.String())
			}
			const warning = "no complexity or activity routing, only keywords and pins"
			if strings.Contains(logs.String(), warning) != tc.warn {
				t.Fatalf("warning = %s; want present=%t", logs.String(), tc.warn)
			}
		})
	}
}

func TestCatalogCapabilityFallbackWarnings(t *testing.T) {
	row, err := fixture.LoadAs[fixture.RouteCase](t.Context(), "route/vision-auto-explicit-zero.json")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(row.Given.Catalog.Value)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture.json"), data, 0o600); err != nil { // #nosec G703 -- The fixture path is test-owned.
		t.Fatal(err)
	}
	var logs bytes.Buffer
	loaded, err := loadCatalogs(dir, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil || !loaded.ready.Load() {
		t.Fatalf("fixture failed to load: %v, %s", err, logs.String())
	}
	const missing = "json_path=/models/deepseek-flash/capability/medium/default"
	const zero = "json_path=/models/glm-5.4/capability/medium/default"
	if strings.Count(logs.String(), missing) != 1 || strings.Contains(logs.String(), zero) {
		t.Fatalf("a missing default must warn once and an explicit zero must not warn: %s", logs.String())
	}
	logs.Reset()
	if err := loaded.reload(); err != nil || strings.Contains(logs.String(), missing) {
		t.Fatalf("unchanged catalog must not repeat its warning: %v, %s", err, logs.String())
	}
}

func TestCatalogReload(t *testing.T) {
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data := readCatalogFixture(t, root)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	dir := t.TempDir()
	catalogs, err := loadCatalogs(dir, logger)
	if err != nil {
		t.Fatal(err)
	}
	_, h := wireRouter(flow.Deps{Catalogs: catalogs}, server.Deps{
		Keys: server.Keys{Current: []byte("test-key-not-secret")}, Ready: catalogs.ready.Load,
		CatalogReloadErrors: catalogs.reloadErrors.Load, Logger: logger,
	})
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		return w
	}
	reload := func() {
		t.Helper()
		if err := catalogs.reload(); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil { // #nosec G703 -- The test harness supplies this fixture path.
			t.Fatal(err)
		}
	}
	if got := get("/readyz"); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("empty directory readiness: %d", got.Code)
	}
	// Use a symlink like a projected Kubernetes catalog mount.
	const name = "org%2Fteam.json"
	write("first", data)
	path := filepath.Join(dir, name)
	if err := os.Symlink("first", path); err != nil {
		t.Fatal(err)
	}
	reload()
	first, ok := catalogs.Get("org/team")
	if !ok || get("/readyz").Code != http.StatusOK {
		t.Fatal("first valid catalog did not load for org/team or enable readiness")
	}
	reload()
	if current, _ := catalogs.Get("org/team"); current.Version() != first.Version() {
		t.Fatal("unchanged catalog was replaced")
	}
	if strings.Count(logs.String(), "no complexity or activity routing, only keywords and pins") != 1 {
		t.Fatalf("expected one warning for the live catalog with no classifier: %s", logs.String())
	}
	data = bytes.Replace(data, []byte(`"mode": "balanced"`), []byte(`"mode": "cost"`), 1)
	write("second", data)
	next := filepath.Join(dir, "next")
	if err := os.Symlink("second", next); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	reload()
	changed, _ := catalogs.Get("org/team")
	if changed.Mode() != "cost" || changed.Version() == first.Version() {
		t.Fatalf("changed catalog not published: %s", changed.Mode())
	}

	const private = "synthetic private catalog value"
	invalid := bytes.Replace(data, []byte(`"mode": "cost"`), []byte(`"mode": "`+private+`"`), 1)
	invalid = bytes.Replace(invalid, []byte(`"state": "live"`), []byte(`"state": "`+private+`"`), 1)
	write("second", invalid)
	write("bad%2.json", data)
	write("bad%20tenant.json", data)
	reload()
	if current, _ := catalogs.Get("org/team"); current.Version() != changed.Version() {
		t.Fatal("invalid replacement displaced the last good catalog")
	}
	for _, tenant := range []string{"bad%2", "bad tenant"} {
		if _, ok := catalogs.Get(tenant); ok {
			t.Fatalf("invalid tenant %q loaded", tenant)
		}
	}
	metrics := get("/metrics").Body.String()
	if !strings.Contains(metrics, "\nrouter_catalog_reload_errors_total 3\n") {
		t.Fatalf("missing catalog fault count: %s", metrics)
	}
	for _, want := range []string{name, "bad%2.json", "bad%20tenant.json"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("catalog fault did not log %s", want)
		}
	}
	for _, fault := range []string{"/mode", "/rollout/state"} {
		found := false
		for line := range strings.SplitSeq(logs.String(), "\n") {
			if strings.Contains(line, name) && strings.Contains(line, "json_path="+fault) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("catalog %s did not log JSON path %s", name, fault)
		}
	}
	if strings.Contains(logs.String(), private) {
		t.Fatal("catalog contents were logged")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	reload()
	reload()
	if current, _ := catalogs.Get("org/team"); current.Version() != changed.Version() || get("/readyz").Code != http.StatusOK {
		t.Fatal("removed catalog lost its last good version or disabled readiness")
	}
	if got := strings.Count(logs.String(), "catalog file removed"); got != 1 {
		t.Fatalf("removal logged %d times, want 1", got)
	}
}
