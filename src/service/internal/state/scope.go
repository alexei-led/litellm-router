package state

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	scopeSeparator = 0x1F
	defaultChild   = "main"
)

// ScopeHash returns the §3 scope key: SHA-256 over the five identity values
// joined by 0x1F. An empty child defaults to "main". No session means no scope
// (contract §3 "No session: the service rates the request with no state").
func ScopeHash(tenant, group, principal, session, child string) ([32]byte, bool) {
	if session == "" {
		return [32]byte{}, false
	}
	if child == "" {
		child = defaultChild
	}
	var joined strings.Builder
	joined.Grow(len(tenant) + len(group) + len(principal) + len(session) + len(child) + 4)
	for i, value := range [...]string{tenant, group, principal, session, child} {
		if i > 0 {
			joined.WriteByte(scopeSeparator)
		}
		joined.WriteString(value)
	}
	return sha256.Sum256([]byte(joined.String())), true
}

// ScopeKey is the §7.1 scope record key: rr:s:{<scope-hash-hex>}.
func ScopeKey(hash [32]byte) string {
	return "rr:s:{" + hex.EncodeToString(hash[:]) + "}"
}

// ModelHoldKey is the §7.1 model hold key: rr:h:<tenant>:m:<model>.
func ModelHoldKey(tenant, model string) string {
	return "rr:h:" + tenant + ":m:" + model
}

// AccountHoldKey is the §7.1 account hold key: rr:h:<tenant>:a:<account>.
func AccountHoldKey(tenant, account string) string {
	return "rr:h:" + tenant + ":a:" + account
}

// EventKey hashes the event kind and its deduplication identity (§7.1).
func EventKey(parts ...string) string {
	hash := sha256.Sum256([]byte(strings.Join(parts, string(rune(scopeSeparator)))))
	return "rr:d:{" + hex.EncodeToString(hash[:]) + "}"
}
