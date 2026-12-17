package turn

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

const failureWindow = 40

// Failure identifies a normalized diagnostic and the zero-based message index
// of its second occurrence. Table compares signatures; Auto also uses Index.
type Failure struct {
	Signature string
	Index     int
}

type callPosition struct{ index, part int }

func (p callPosition) before(q callPosition) bool {
	return p.index < q.index || p.index == q.index && p.part < q.part
}

// RepeatedFailure finds the latest pair of equal error signatures with an
// edit call strictly between the two failing calls (contract §6.1).
func RepeatedFailure(v protocol.TurnView) (Failure, bool) {
	start := max(0, len(v.Messages)-1-failureWindow)
	// The first result in the window may answer a call outside it.
	from := start
	for i := start - 1; i >= 0; i-- {
		if v.Messages[i].Role == roleAssistant {
			from = i
			break
		}
	}

	var latest Failure
	var edits []callPosition
	caller, positions := -1, make(map[string]int)
	firstBySignature := make(map[string]callPosition)
	for offset, message := range v.Messages[from:] {
		i := from + offset
		switch message.Role {
		case roleAssistant:
			caller = i
			clear(positions)
			for pos, part := range message.Parts {
				if part.Kind != protocol.KindToolUse {
					continue
				}
				if _, exists := positions[part.ToolUseID]; !exists {
					positions[part.ToolUseID] = pos
				}
				if part.Act == protocol.ActCode || part.Act == protocol.ActDocs {
					edits = append(edits, callPosition{i, pos})
				}
			}
		case roleUser:
			if i < start {
				continue
			}
			for _, part := range message.Parts {
				if part.Kind != protocol.KindToolResult || !part.IsError {
					continue
				}
				sig := signatureOf(part.Text)
				if sig == "" {
					continue
				}
				pos, found := positions[part.ToolUseID]
				if !found {
					pos = -1
				}
				call := callPosition{caller, pos}
				first, seen := firstBySignature[sig]
				if seen {
					end := sort.Search(len(edits), func(j int) bool { return !edits[j].before(call) })
					if end > 0 && first.before(edits[end-1]) {
						// Overwriting the match gives the same newest-second
						// ordering as the native router's backward search.
						latest = Failure{sig, i}
					}
				}
				// Only the earliest call can maximize the interval in which
				// an intervening edit can fall for subsequent results.
				if !seen || call.before(first) {
					firstBySignature[sig] = call
				}
			}
		}
	}
	return latest, latest.Signature != ""
}

// The patterns are compiled once and used read-only. Order follows
// claude-model-router lib/facts.mjs:123-139,146-154.
var (
	reminder    = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	ansiEscape  = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	stackLine   = diagnosticPattern(`([ \t]*[aA][tT][ \t]+[^\n]+\.[a-zA-Z]+):\d+(?::\d+)?(\)?)[ \t]*`)
	location    = diagnosticPattern(`([ \t]*[lL][oO][cC][aA][tT][iI][oO][nN]:[ \t]*['"]?[^\n'"]+\.[a-zA-Z]+):\d+(?::\d+)?(['"]?)[ \t]*`)
	duration    = diagnosticPattern(`([ \t]*(?:#[ \t]*)?duration_ms:?[ \t]+)\d+(?:\.\d+)?[ \t]*`)
	jestTiming  = diagnosticPattern(`([ \t]*✕[ \t]+[^\n\x{2028}\x{2029}]+) \(\d+(?:\.\d+)? ms\)`)
	lineEndings = strings.NewReplacer("\r\n", "\n", "\r", "\n")
)

func diagnosticPattern(body string) *regexp.Regexp {
	// Go's multiline anchors cover LF only. JavaScript also recognizes these
	// separators after CR has been normalized to LF.
	const separator = `[\x{2028}\x{2029}]`
	return regexp.MustCompile(`(?m)(^|` + separator + `)` + body + `($|` + separator + `)`)
}

func maskDiagnostics(text string, pattern *regexp.Regexp, replacement string) string {
	var out []byte
	for {
		m := pattern.FindStringSubmatchIndex(text)
		if m == nil {
			if out == nil {
				return text
			}
			return string(append(out, text...))
		}
		// Keep both separators unchanged and let the next match reuse the
		// trailing separator as its leading boundary.
		out = append(out, text[:m[3]]...)
		out = pattern.ExpandString(out, replacement, text, m)
		text = text[m[len(m)-2]:]
	}
}

func signatureOf(text string) string {
	text = strings.TrimFunc(reminder.ReplaceAllString(text, ""), jsSpace)
	text = ansiEscape.ReplaceAllString(text, "")
	text = lineEndings.Replace(text)
	text = maskDiagnostics(text, stackLine, "$2:#$3")
	text = maskDiagnostics(text, location, "$2:#$3")
	text = maskDiagnostics(text, duration, "$2#")
	text = maskDiagnostics(text, jestTiming, "$2 (# ms)")
	text = strings.TrimFunc(text, jsSpace)
	if text == "" {
		return ""
	}
	const prime = 0x100000001b3
	hash := uint64(0xcbf29ce484222325)
	for _, r := range text {
		if r > 0xffff {
			hi, lo := utf16.EncodeRune(r)
			hash = (hash ^ uint64(hi)) * prime // #nosec G115 -- A valid non-BMP rune yields a nonnegative UTF-16 high surrogate.
			r = lo
		}
		hash = (hash ^ uint64(r)) * prime // #nosec G115 -- String iteration and UTF-16 encoding yield nonnegative code units.
	}
	return strconv.FormatUint(hash, 16)
}

// jsSpace matches String.trim's whitespace and line terminators.
func jsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
