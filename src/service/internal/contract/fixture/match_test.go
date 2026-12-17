package fixture

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestMatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		expected, actual any
		wantError        string
	}{
		{"uuid", "<uuid7>", "018bcfe5-6800-7000-B000-000000000000", ""},
		{"wrong-version", "<uuid7>", "018bcfe5-6800-4000-b000-000000000000", "<uuid7>"},
		{"wrong-variant", "<uuid7>", "018bcfe5-6800-7000-1000-000000000000", "<uuid7>"},
		{"receipt", "<receipt>", strings.Repeat("_", 122), ""},
		{"padded-receipt", "<receipt>", strings.Repeat("_", 121) + "=", "<receipt>"},
		{"timestamp", "<ts>", json.Number("18446744073709551615"), ""},
		{"timestamp-overflow", "<ts>", json.Number("18446744073709551616"), "<ts>"},
		{"timestamp-string", "<ts>", "1700", "<ts>"},
		{"timestamp-negative", "<ts>", -1, "<ts>"},
		{"timestamp-fraction", "<ts>", 0.1, "<ts>"},
		{"sha256", "<sha256>", strings.Repeat("a", 64), ""},
		{"uppercase-sha256", "<sha256>", strings.Repeat("A", 64), "<sha256>"},
		{"nested", object{"list": []any{0, "<any>"}}, object{"list": []any{json.Number("0e10"), nil}}, ""},
		{"wrong-order", []any{1, 2}, []any{2, 1}, "$[0]"},
		{"wrong-size", []any{}, []any{0}, "length"},
		{"missing-any", object{"value": "<any>"}, object{}, "$.value"},
		{"extra", object{}, object{"extra": 0}, "unexpected keys"},
		{"unknown", object{"other": []any{"<unknown>"}}, object{}, "$.other[0]: unknown matcher"},
		{"literal", "<not a token>", "<not a token>", ""},
		{"numbers-by-value", json.Number("9007199254740993.0"), json.Number("9007199254740993"), ""},
		{"numbers-distinct", json.Number("9007199254740992"), json.Number("9007199254740993"), "differ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Match(tc.expected, tc.actual)
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("Match error = %v, want %q", err, tc.wantError)
			}
		})
	}
}

func TestTypedFixtureAccess(t *testing.T) {
	for _, tc := range []struct {
		name     string
		relative bool
	}{{"route/new-ask.json", true}, {"route/hold-ordered.json", false}} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LoadAs[RouteCase](t.Context(), tc.name)
			if err != nil {
				t.Fatal(err)
			}
			if (got.Given.Catalog.Path != nil) != tc.relative || len(got.Given.Catalog.Value.Models) == 0 {
				t.Fatal("expected a resolved catalog and preserved reference form")
			}
			if got.Expect.Reply == nil || got.Expect.Reply.Decision == nil {
				t.Fatal("expected a typed reply")
			}
		})
	}
	http, err := LoadAs[HTTPCase](t.Context(), "http/attempt.json")
	if err != nil {
		t.Fatal(err)
	}
	value, err := http.Request.DecodeBody()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := value.(contract.Attempt); !ok {
		t.Fatalf("expected attempt, got %T", value)
	}
	oversize, err := LoadAs[HTTPCase](t.Context(), "http/route-too-large.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := oversize.Request.BodyBytes(); len(got) <= 8<<20 || got[0] != ' ' || got[len(got)-1] != ' ' {
		t.Fatal("expected an oversize ASCII body")
	}
	if _, err := LoadAs[RouteCase](t.Context(), "http/attempt.json"); err == nil {
		t.Fatal("accepted the wrong fixture type")
	}
	if _, err := Load(t.Context(), "../fixture-format.json"); err == nil {
		t.Fatal("loaded a file outside the fixture directory")
	}
}

func TestCancelledFixtureLoad(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Load(ctx, "catalog.json"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
