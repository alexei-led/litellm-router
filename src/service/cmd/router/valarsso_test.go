package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const testValarToken = "vlrsso_test"

func writeValarFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func valarTestPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "config.json")
}

func testValarSecret(path string) (func(string) (string, bool), *bytes.Buffer) {
	logger, logs := valarTestLogger()
	return valarSecret(valarTestEnv, newValarSSO(path, logger)), logs
}

func valarTestLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func valarTestEnv(name string) (string, bool) {
	if name == valarSecretName {
		return "env-valar-key", true
	}
	return "", false
}

func assertNoValarTokenInLogs(t *testing.T, logs *bytes.Buffer) {
	t.Helper()
	if strings.Contains(logs.String(), valarTokenPrefix) {
		t.Fatalf("log contains token text: %s", logs.String())
	}
}

func TestValarSecretUsesSignIn(t *testing.T) {
	path := valarTestPath(t)
	writeValarFile(t, path, `{"api_key":"`+testValarToken+`","endpoint":"https://api.valarhq.ai/v1"}`)
	secret, logs := testValarSecret(path)
	if got, ok := secret(valarSecretName); !ok || got != testValarToken {
		t.Fatalf("secret = %q, %v; want the sign-in token", got, ok)
	}
	if !strings.Contains(logs.String(), "using the Valar CLI sign-in") {
		t.Fatalf("missing sign-in log line: %s", logs.String())
	}
	assertNoValarTokenInLogs(t, logs)
}

func TestValarSecretEndpointForms(t *testing.T) {
	for _, tc := range []struct{ name, endpoint string }{
		{"absent", ""},
		{"origin", "https://api.valarhq.ai"},
		{"origin slash", "https://api.valarhq.ai/"},
		{"v1", "https://api.valarhq.ai/v1"},
		{"v1 slash", "https://api.valarhq.ai/v1/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := valarTestPath(t)
			body := `{"api_key":"` + testValarToken + `"`
			if tc.endpoint != "" {
				body += `,"endpoint":"` + tc.endpoint + `"`
			}
			writeValarFile(t, path, body+"}")
			secret, logs := testValarSecret(path)
			if got, ok := secret(valarSecretName); !ok || got != testValarToken {
				t.Fatalf("endpoint %q: secret = %q, %v; want the sign-in token", tc.endpoint, got, ok)
			}
			assertNoValarTokenInLogs(t, logs)
		})
	}
}

func TestValarSecretFallsBackToEnv(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"ended", `{"api_key":"vlrsso_test","sso_ended_at":"2026-12-12T00:00:00Z"}`},
		{"wrong prefix", `{"api_key":"vlar_test"}`},
		{"empty token", `{"api_key":"vlrsso_"}`},
		{"wrong endpoint", `{"api_key":"vlrsso_test","endpoint":"https://api.valarhq.ai/v2"}`},
		{"other host", `{"api_key":"vlrsso_test","endpoint":"https://example.com/v1"}`},
		{"space", `{"api_key":"vlrsso_te st"}`},
		{"comma", `{"api_key":"vlrsso_test,token"}`},
		{"control", `{"api_key":"vlrsso_test\u0001"}`},
		{"non-ascii", `{"api_key":"vlrsso_tést"}`},
		{"token too long", `{"api_key":"vlrsso_` + strings.Repeat("a", maxValarTokenBytes) + `"}`},
		{"bad json", `{"api_key":`},
		{"duplicate member", `{"api_key":"vlrsso_test","api_key":"vlrsso_second"}`},
		{"empty file", ``},
		{"json null", `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := valarTestPath(t)
			writeValarFile(t, path, tc.body)
			secret, logs := testValarSecret(path)
			if got, ok := secret(valarSecretName); !ok || got != "env-valar-key" {
				t.Fatalf("secret = %q, %v; want the environment fallback", got, ok)
			}
			if !strings.Contains(logs.String(), "not using the Valar CLI sign-in") {
				t.Fatalf("missing fallback log line: %s", logs.String())
			}
			assertNoValarTokenInLogs(t, logs)
		})
	}
}

func TestValarSecret_RejectsUnsafeFile(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		link         bool
	}{
		{"symlink", "symlink", true},
		{"directory", "not a regular file", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir()
			if tc.link {
				target := filepath.Join(path, "target.json")
				writeValarFile(t, target, `{"api_key":"`+testValarToken+`"}`)
				path = filepath.Join(path, "config.json")
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			secret, logs := testValarSecret(path)
			if got, ok := secret(valarSecretName); !ok || got != "env-valar-key" {
				t.Fatalf("secret = %q, %v; want the environment fallback", got, ok)
			}
			if !strings.Contains(logs.String(), tc.reason) {
				t.Fatalf("log = %q, want reason %q", logs, tc.reason)
			}
			assertNoValarTokenInLogs(t, logs)
		})
	}
}

func TestValarSecretSizeCap(t *testing.T) {
	body := `{"api_key":"` + testValarToken + `"}`
	t.Run("at cap accepted", func(t *testing.T) {
		path := valarTestPath(t)
		writeValarFile(t, path, body+strings.Repeat(" ", maxValarFileBytes-len(body)))
		secret, logs := testValarSecret(path)
		if got, ok := secret(valarSecretName); !ok || got != testValarToken {
			t.Fatalf("at cap: secret = %q, %v; want the sign-in token", got, ok)
		}
		assertNoValarTokenInLogs(t, logs)
	})
	t.Run("over cap falls back", func(t *testing.T) {
		path := valarTestPath(t)
		writeValarFile(t, path, body+strings.Repeat(" ", maxValarFileBytes-len(body)+1))
		secret, logs := testValarSecret(path)
		if got, ok := secret(valarSecretName); !ok || got != "env-valar-key" {
			t.Fatalf("over cap: secret = %q, %v; want the environment fallback", got, ok)
		}
		if !strings.Contains(logs.String(), "size cap") {
			t.Fatalf("missing size reason: %s", logs.String())
		}
		assertNoValarTokenInLogs(t, logs)
	})
}

func TestValarSecretRotation(t *testing.T) {
	path := valarTestPath(t)
	secret, logs := testValarSecret(path)

	writeValarFile(t, path, `{"api_key":"vlrsso_first"}`)
	if got, ok := secret(valarSecretName); !ok || got != "vlrsso_first" {
		t.Fatalf("first: secret = %q, %v", got, ok)
	}
	writeValarFile(t, path, `{"api_key":"vlrsso_second_longer"}`)
	if got, ok := secret(valarSecretName); !ok || got != "vlrsso_second_longer" {
		t.Fatalf("second: secret = %q, %v", got, ok)
	}

	writeValarFile(t, path, `{"api_key":`)
	if got, ok := secret(valarSecretName); !ok || got != "env-valar-key" {
		t.Fatalf("bad rewrite: secret = %q, %v", got, ok)
	}
	secret(valarSecretName)
	if got := strings.Count(logs.String(), "not using the Valar CLI sign-in"); got != 1 {
		t.Fatalf("fallback log lines = %d, want 1 for an unchanged file", got)
	}

	writeValarFile(t, path, `{"api_key":"vlrsso_third"}`)
	if got, ok := secret(valarSecretName); !ok || got != "vlrsso_third" {
		t.Fatalf("third: secret = %q, %v", got, ok)
	}
	assertNoValarTokenInLogs(t, logs)
}

func TestValarSecretFileAppearsAndDisappears(t *testing.T) {
	path := valarTestPath(t)
	secret, logs := testValarSecret(path)

	if got, ok := secret(valarSecretName); !ok || got != "env-valar-key" {
		t.Fatalf("missing: secret = %q, %v", got, ok)
	}
	writeValarFile(t, path, `{"api_key":"`+testValarToken+`"}`)
	if got, ok := secret(valarSecretName); !ok || got != testValarToken {
		t.Fatalf("appeared: secret = %q, %v", got, ok)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got, ok := secret(valarSecretName); !ok || got != "env-valar-key" {
		t.Fatalf("removed: secret = %q, %v", got, ok)
	}
	assertNoValarTokenInLogs(t, logs)
}

func TestValarSecretAbsentWithoutFileAndEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.json")
	logger, logs := valarTestLogger()
	secret := valarSecret(func(string) (string, bool) { return "", false }, newValarSSO(path, logger))
	if got, ok := secret(valarSecretName); ok {
		t.Fatalf("secret = %q, want absent", got)
	}
	assertNoValarTokenInLogs(t, logs)
}

func TestValarSecretUnsetFileUsesEnv(t *testing.T) {
	if newValarSSO("", slog.New(slog.DiscardHandler)) != nil {
		t.Fatal("an empty path must turn the sign-in feature off")
	}
	secret := valarSecret(valarTestEnv, nil)
	if got, ok := secret(valarSecretName); !ok || got != "env-valar-key" {
		t.Fatalf("secret = %q, %v; want the environment value", got, ok)
	}
}

func TestValarSecretOtherNamesPassThrough(t *testing.T) {
	path := valarTestPath(t)
	writeValarFile(t, path, `{"api_key":"`+testValarToken+`"}`)
	logger, _ := valarTestLogger()
	called := false
	env := func(name string) (string, bool) {
		called = true
		return "other-key", name == "OTHER_SECRET"
	}
	secret := valarSecret(env, newValarSSO(path, logger))
	if got, ok := secret("OTHER_SECRET"); !ok || got != "other-key" || !called {
		t.Fatalf("other name: secret = %q, %v, env called = %v", got, ok, called)
	}
}

func TestValarSecretConcurrent(t *testing.T) {
	path := valarTestPath(t)
	writeValarFile(t, path, `{"api_key":"`+testValarToken+`"}`)
	secret, logs := testValarSecret(path)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, ok := secret(valarSecretName); !ok || got != testValarToken {
				t.Errorf("secret = %q, %v; want the sign-in token", got, ok)
			}
		}()
	}
	wg.Wait()
	assertNoValarTokenInLogs(t, logs)
}
