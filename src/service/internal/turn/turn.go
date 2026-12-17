package turn

import (
	"strings"

	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

const (
	roleUser      = "user"
	roleAssistant = "assistant"
	mainChild     = "main"
)

// Point is the turn point of contract §6.
type Point string

const (
	// NewAsk is a user message with non-harness text and no tool result.
	NewAsk Point = "new_ask"
	// Continuation is a user message of tool results and harness text only.
	Continuation Point = "continuation"
	// None is no messages, a last message that is not user, or neither rule.
	None Point = "none"
)

// IsHarness reports whether text starts with one of the harness prefixes of
// contract §6. It checks the original text, without trimming whitespace.
func IsHarness(text string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if prefix != "" && strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// Classify returns the point of the turn per the contract §6 table.
func Classify(v protocol.TurnView, prefixes []string) Point {
	last, ok := v.Last()
	if !ok || last.Role != roleUser {
		return None
	}
	text, toolResult, continuationBlocks := false, false, true
	for _, part := range last.Parts {
		switch part.Kind {
		case protocol.KindToolResult:
			toolResult = true
		case protocol.KindText:
			if !IsHarness(part.Text, prefixes) {
				text = true
			}
		default:
			// An image, a tool_use or a thinking block is neither a human
			// ask nor a continuation block.
			continuationBlocks = false
		}
	}
	switch {
	case text && !toolResult:
		return NewAsk
	case !text && continuationBlocks:
		return Continuation
	default:
		return None
	}
}

// SpawnAsk returns the classifier text of a spawn request: the final user
// message's non-harness text parts joined with "\n". It reports false when the
// final message is missing or not user, or the joined text is only whitespace;
// contract §6 sends that case to classifier-unavailable handling.
func SpawnAsk(v protocol.TurnView, prefixes []string) (string, bool) {
	last, ok := v.Last()
	if !ok || last.Role != roleUser {
		return "", false
	}
	var texts []string
	for _, part := range last.Parts {
		if part.Kind != protocol.KindText || IsHarness(part.Text, prefixes) {
			continue
		}
		texts = append(texts, part.Text)
	}
	joined := strings.Join(texts, "\n")
	if strings.TrimSpace(joined) == "" {
		return "", false
	}
	return joined, true
}

// IsSpawn reports whether the scope is a child scope without a record, the
// spawn point of contract §6. The adapter supplies "main" when the
// X-Claude-Code-Agent-Id header is absent (contract §3).
func IsSpawn(child string, hasRecord bool) bool {
	return child != mainChild && !hasRecord
}

// ReviewDue reports whether a continuation is a review point: reviews are
// enabled and either the request counter is on the interval or a review was
// deferred. n is the incremented request counter of §7.3 begin. every == 0
// disables reviews even when one was deferred (contract §7.3).
func ReviewDue(n, every uint64, deferred bool) bool {
	return every != 0 && (deferred || n%every == 0)
}
