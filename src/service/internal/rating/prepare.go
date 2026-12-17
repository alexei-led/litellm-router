// Package rating prepares classifier requests and obtains classifier advice.
// Advice has act = uncertain when activity was not asked or not returned.
// Secret assignments deliberately over-mask: redact to the end of the line, to
// the closing quote (up to 4 KiB) for quoted values, or the whole next line for
// a blank value unless that line has an equally or less indented sibling key.
package rating

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

type Message struct {
	Role  string
	Texts []string
}

type Input struct {
	Current  []string
	Dialogue []Message
	Goal     string
	Step     string
	Routes   contract.CatalogRouteTable
	Activity bool
}

type Limits struct {
	RecentTurns  int
	MaxTextChars int
}

type Turn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type Request struct {
	CurrentRequest string
	RecentDialogue []Turn
	ActiveGoal     string
	CurrentStep    string
	Routes         contract.CatalogRouteTable
	Activity       bool
	startup        bool // One synthetic request, outside the routing breaker.
}

var (
	reminder  = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	pem       = regexp.MustCompile(`-----BEGIN ((?:[A-Z0-9]+ )*PRIVATE KEY)-----`)
	pemEnd    = regexp.MustCompile(`(?m)^-----END ((?:[A-Z0-9]+ )*PRIVATE KEY)-----[\t \r]*$`)
	authToken = regexp.MustCompile(`(?i)\b(?:Bearer|ApiKey)(?:[ \t]+|[ \t]*\r?\n[ \t]+)([a-z0-9._~+/=-]+)`)
	apiToken  = regexp.MustCompile(`\b(?:sk|pk|api)[-_][A-Za-z0-9_-]{12,}\b`)
	awsKey    = regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)
)

const (
	secretMask    = "[secret]"
	maxQuoteBytes = 4 * 1024
)

// Prepare restricts egress to the contract's text and route fields.
func Prepare(in Input, c Limits, prefixes []string) Request {
	prepare := func(texts []string) string {
		kept := make([]string, 0, len(texts))
		for _, text := range texts {
			drop := false
			for _, prefix := range prefixes {
				if prefix != "" && strings.HasPrefix(text, prefix) {
					drop = true
					break
				}
			}
			if !drop {
				// As in lib/facts.mjs:5,146, an embedded unterminated opener
				// has no matching span. A leading opener is a harness block.
				kept = append(kept, reminder.ReplaceAllString(text, ""))
			}
		}
		text := strings.Join(kept, "\n")
		text = maskPEM(text)
		text = maskAssignments(text)
		lower := strings.ToLower(text)
		if strings.Contains(lower, "bearer") || strings.Contains(lower, "apikey") {
			text = maskAuthTokens(text)
		}
		if strings.Contains(text, "sk-") || strings.Contains(text, "sk_") ||
			strings.Contains(text, "pk-") || strings.Contains(text, "pk_") ||
			strings.Contains(text, "api-") || strings.Contains(text, "api_") {
			text = apiToken.ReplaceAllString(text, secretMask)
		}
		if strings.Contains(text, "AKIA") || strings.Contains(text, "ASIA") {
			text = awsKey.ReplaceAllString(text, secretMask)
		}
		// Trimming before masking would lose the first line's indentation.
		return clip(strings.TrimSpace(text), c.MaxTextChars)
	}
	out := Request{CurrentRequest: prepare(in.Current), Routes: in.Routes, Activity: in.Activity, RecentDialogue: []Turn{}}
	if in.Activity {
		out.ActiveGoal = prepare([]string{in.Goal})
		out.CurrentStep = prepare([]string{in.Step})
	}
	for _, message := range slices.Backward(in.Dialogue) {
		if len(out.RecentDialogue) >= c.RecentTurns {
			break
		}
		if message.Role != "user" && message.Role != "assistant" {
			continue
		}
		if text := prepare(message.Texts); text != "" {
			out.RecentDialogue = append(out.RecentDialogue, Turn{Role: message.Role, Text: text})
		}
	}
	slices.Reverse(out.RecentDialogue)
	return out
}

func maskPEM(text string) string {
	var out strings.Builder
	for {
		begin := pem.FindStringSubmatchIndex(text)
		if begin == nil {
			out.WriteString(text)
			return out.String()
		}
		out.WriteString(text[:begin[0]])
		out.WriteString(secretMask)
		label := text[begin[2]:begin[3]]
		text = text[begin[1]:]
		for {
			end := pemEnd.FindStringSubmatchIndex(text)
			if end == nil {
				return out.String()
			}
			matching := end[0] > 0 && text[end[2]:end[3]] == label
			text = text[end[1]:]
			if matching {
				break
			}
		}
	}
}

// Scan separators once without interpreting shell or structured text.
func maskAssignments(text string) string {
	var out strings.Builder
	written := 0
	for scan := 0; scan < len(text); {
		n := strings.IndexAny(text[scan:], "=:")
		if n < 0 {
			break
		}
		sep := scan + n
		scan = sep + 1
		if !secretKey(text[written:sep]) {
			continue
		}
		start, end := assignmentValue(text, scan)
		if start == end {
			continue
		}
		out.WriteString(text[written:start])
		out.WriteString(secretMask)
		written, scan = end, end
	}
	if written == 0 {
		return text
	}
	out.WriteString(text[written:])
	return out.String()
}

func secretKey(before string) bool {
	before = strings.TrimRight(before, " \t")
	if len(before) == 0 {
		return false
	}
	var quote byte
	if last := before[len(before)-1]; last == '\'' || last == '"' {
		quote = last
		before = before[:len(before)-1]
	}
	i := len(before)
	for i > 0 && keyByte(before[i-1]) {
		i--
	}
	if quote != 0 && (i == 0 || before[i-1] != quote) {
		return false
	}
	return hasSecretSuffix(before[i:])
}

func hasSecretSuffix(key string) bool {
	for _, suffix := range [...]string{"password", "secret", "token", "api_key", "api-key", "apikey"} {
		if len(key) >= len(suffix) && strings.EqualFold(key[len(key)-len(suffix):], suffix) {
			return true
		}
	}
	return false
}

func keyByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-'
}

func assignmentValue(text string, afterSeparator int) (int, int) {
	value := strings.TrimLeftFunc(text[afterSeparator:], func(r rune) bool {
		return r != '\r' && r != '\n' && unicode.IsSpace(r)
	})
	start := len(text) - len(value)
	if value == "" {
		return start, start
	}
	switch value[0] {
	case '\r', '\n':
		start++
		if strings.HasPrefix(value, "\r\n") {
			start++
		}
		end := lineEnd(text, start)
		keyLine := 1 + strings.LastIndexAny(text[:afterSeparator], "\r\n")
		if isSiblingKey(text[keyLine:afterSeparator], text[start:end]) {
			return start, start
		}
		return start, end
	case '\'', '"':
		bound := min(len(text), start+maxQuoteBytes)
		for i := start + 1; i < bound; i++ {
			if text[i] == value[0] {
				return start, i + 1
			}
			if text[i] == '\\' {
				i++
			}
		}
		return start, bound
	default:
		return start, lineEnd(text, start)
	}
}

func lineEnd(text string, start int) int {
	if n := strings.IndexAny(text[start:], "\r\n"); n >= 0 {
		return start + n
	}
	return len(text)
}

func isSiblingKey(keyLine, nextLine string) bool {
	next := strings.TrimLeft(nextLine, " \t")
	if len(nextLine)-len(next) > len(keyLine)-len(strings.TrimLeft(keyLine, " \t")) {
		return false
	}
	_, sep := keyAtStart(next)
	if sep < 0 {
		return false
	}
	rest := next[sep+1:]
	if next[sep] == '=' {
		return strings.ContainsFunc(rest, func(r rune) bool { return r != '=' && !unicode.IsSpace(r) })
	}
	return rest == "" || len(strings.TrimLeftFunc(rest, unicode.IsSpace)) < len(rest)
}

// keyAtStart recognizes a potential assignment, without classifying its value.
func keyAtStart(text string) (string, int) {
	if text == "" {
		return "", -1
	}
	var start int
	if text[0] == '\'' || text[0] == '"' {
		start++
	}
	i := start
	for i < len(text) && keyByte(text[i]) {
		i++
	}
	if i == start {
		return "", -1
	}
	key := text[start:i]
	if start != 0 {
		if i == len(text) || text[i] != text[0] {
			return "", -1
		}
		i++
	}
	for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
		i++
	}
	if i == len(text) || (text[i] != '=' && text[i] != ':') {
		return "", -1
	}
	return key, i
}

func maskAuthTokens(text string) string {
	var out strings.Builder
	written := 0
	for _, m := range authToken.FindAllStringSubmatchIndex(text, -1) {
		credential := text[m[2]:]
		end := m[1]
		if key, sep := keyAtStart(credential); sep >= 0 {
			if hasSecretSuffix(key) {
				// The assignment pass already masked its value.
				continue
			}
			length := m[3] - m[2]
			// A trailing '=' on an ordinary credential is padding, not a key.
			padding := sep == len(key) && sep < length && strings.Trim(credential[sep:length], "=") == ""
			if !padding {
				end = min(end, m[2]+sep)
			}
		}
		out.WriteString(text[written:m[0]])
		out.WriteString(secretMask)
		written = end
	}
	if written == 0 {
		return text
	}
	out.WriteString(text[written:])
	return out.String()
}

func clip(text string, max int) string {
	runes := []rune(text)
	if max <= 0 {
		return ""
	}
	if len(runes) <= max {
		return text
	}
	marker := []rune(" […] ")
	if max <= len(marker) {
		return string(runes[:max])
	}
	room := max - len(marker)
	head := (room + 1) / 2
	return string(runes[:head]) + string(marker) + string(runes[len(runes)-(room-head):])
}
