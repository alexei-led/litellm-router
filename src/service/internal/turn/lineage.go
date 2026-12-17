package turn

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

// Lineage returns the message count and the prefix hash of contract §6. The
// hash covers messages 0..count-2 as a compact JSON array of Message.Canonical;
// count <= 1 gives sha256("[]"). It is taken over the incoming projection.
func Lineage(v protocol.TurnView) (int, string) {
	count := len(v.Messages)
	return count, prefixHash(v.Messages, count)
}

// PrefixHash hashes the stored-count prefix: messages 0..count-2 as a compact
// JSON array of Message.Canonical. It reports false when count < 1 or
// count > len(v.Messages), which is what row 1.7's BeginInput takes.
func PrefixHash(v protocol.TurnView, count int) (string, bool) {
	if count < 1 || count > len(v.Messages) {
		return "", false
	}
	return prefixHash(v.Messages, count), true
}

// prefixHash frames the canonical messages as an array. The empty array is the
// prefix of zero or one messages (AD-56).
func prefixHash(messages []protocol.Message, count int) string {
	size := 2
	for i := 0; i < count-1; i++ {
		size += len(messages[i].Canonical) + 1
	}
	frame := make([]byte, 0, size)
	frame = append(frame, '[')
	for i := 0; i < count-1; i++ {
		if i > 0 {
			frame = append(frame, ',')
		}
		frame = append(frame, messages[i].Canonical...)
	}
	frame = append(frame, ']')
	sum := sha256.Sum256(frame)
	return hex.EncodeToString(sum[:])
}
