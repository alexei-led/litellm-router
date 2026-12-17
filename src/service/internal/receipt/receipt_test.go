package receipt

import (
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
)

func TestVectors(t *testing.T) {
	t.Parallel()
	rows, err := fixture.LoadAs[[]fixture.ReceiptVector](t.Context(), "vectors/receipt.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			var old []byte
			if row.Input.PreviousKey != nil {
				old = []byte(*row.Input.PreviousKey)
			}
			signer := New([]byte(row.Input.CurrentKey), old)
			got, err := signer.Verify(row.Input.Receipt)
			if row.Expect == nil {
				if !errors.Is(err, ErrBadSignature) || got != (Claims{}) {
					t.Fatalf("invalid receipt verified: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			actual := fixture.ReceiptExpect{ScopeHash: hex.EncodeToString(got.ScopeHash[:]), AttemptID: got.AttemptID, DecisionID: got.DecisionID, Tenant: got.Tenant}
			actual.Seq = strconv.FormatUint(got.Sequence, 10)
			if actual != *row.Expect {
				t.Fatalf("got %+v, want %+v", actual, *row.Expect)
			}
		})
	}
}

func TestSignRoundTrip(t *testing.T) {
	t.Parallel()
	original := []byte("synthetic-key")
	s := New(original, nil)
	claims := Claims{AttemptID: "018bcfe5-6800-7000-8000-000000000001", DecisionID: "018bcfe5-6800-7000-8000-000000000002", Tenant: strings.Repeat("t", 128), Sequence: ^uint64(0), ScopeHash: [32]byte{3}}
	encoded, err := s.Sign(claims)
	if err != nil {
		t.Fatal(err)
	}
	original[0] ^= 1
	got, err := s.Verify(encoded)
	if err != nil || got != claims || len(encoded) != 291 {
		t.Fatalf("round-trip claims differ: %+v, %v", got, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*Claims)
	}{
		{"attempt", func(c *Claims) { c.AttemptID = "bad" }},
		{"decision", func(c *Claims) { c.DecisionID = "018bcfe5-6800-7000-8000-0000000000zz" }},
		{"long tenant", func(c *Claims) { c.Tenant += "x" }},
		{"empty tenant", func(c *Claims) { c.Tenant = "" }},
		{"unicode tenant", func(c *Claims) { c.Tenant = "é" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := claims
			tc.edit(&c)
			if _, err := s.Sign(c); !errors.Is(err, ErrBadSignature) {
				t.Fatalf("got %v", err)
			}
		})
	}
	if _, err := New(nil, nil).Sign(claims); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("empty key: %v", err)
	}
	for _, bad := range []string{encoded + "=", encoded[:50] + "\n" + encoded[50:]} {
		if _, err := s.Verify(bad); !errors.Is(err, ErrBadSignature) {
			t.Fatalf("noncanonical envelope: %v", err)
		}
	}
}
