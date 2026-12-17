// Package receipt authenticates the routing context carried by event receipts.
package receipt

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"strings"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

var ErrBadSignature = contract.ErrBadSignature

// Claims are the authenticated fields of a receipt.
type Claims struct {
	ScopeHash  [32]byte
	AttemptID  string
	DecisionID string
	Sequence   uint64
	Tenant     string
}

// Signer holds the current and optional previous authentication keys.
type Signer struct{ current, previous []byte }

func New(current, previous []byte) *Signer {
	return &Signer{current: append([]byte(nil), current...), previous: append([]byte(nil), previous...)}
}

func uuidBytes(s string) ([]byte, bool) {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return nil, false
	}
	b, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	return b, err == nil && len(b) == 16
}

func uuidString(b []byte) string {
	s := hex.EncodeToString(b)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func validTenant(s string) bool {
	if len(s) < 1 || len(s) > 128 {
		return false
	}
	for _, c := range []byte(s) {
		if c >= 128 {
			return false
		}
	}
	return true
}

func mac(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write(data)
	return h.Sum(nil)[:16]
}

// Sign encodes claims with the current key.
func (s *Signer) Sign(c Claims) (string, error) {
	a, ok := uuidBytes(c.AttemptID)
	if !ok || !validTenant(c.Tenant) || len(s.current) == 0 {
		return "", ErrBadSignature
	}
	d, ok := uuidBytes(c.DecisionID)
	if !ok {
		return "", ErrBadSignature
	}
	b := make([]byte, 74+len(c.Tenant))
	b[0] = 1
	copy(b[1:33], c.ScopeHash[:])
	copy(b[33:49], a)
	copy(b[49:65], d)
	binary.BigEndian.PutUint64(b[65:73], c.Sequence)
	b[73] = byte(len(c.Tenant)) // #nosec G115 -- validTenant caps the byte length at 128.
	copy(b[74:], c.Tenant)
	b = append(b, mac(s.current, b)...)
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Verify authenticates the complete receipt before returning its claims.
func (s *Signer) Verify(text string) (Claims, error) {
	var c Claims
	b, ok := contract.DecodeReceiptEnvelope(text)
	if !ok {
		return c, ErrBadSignature
	}
	n := int(b[73])
	body, signature := b[:len(b)-16], b[len(b)-16:]
	currentOK := len(s.current) != 0 && hmac.Equal(signature, mac(s.current, body))
	previousOK := len(s.previous) != 0 && hmac.Equal(signature, mac(s.previous, body))
	if !currentOK && !previousOK {
		return c, ErrBadSignature
	}
	copy(c.ScopeHash[:], b[1:33])
	c.AttemptID = uuidString(b[33:49])
	c.DecisionID = uuidString(b[49:65])
	c.Sequence = binary.BigEndian.Uint64(b[65:73])
	c.Tenant = string(b[74 : 74+n])
	return c, nil
}
