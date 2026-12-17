package contractfixtures

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

var matcherToken = regexp.MustCompile(`^<[a-zA-Z0-9_-]+>$`)
var matcherPatterns = map[string]*regexp.Regexp{
	"<uuid7>":   regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`),
	"<receipt>": regexp.MustCompile(`^[A-Za-z0-9_-]{122,291}$`),
	"<sha256>":  regexp.MustCompile(`^[0-9a-f]{64}$`),
}
var examples = map[string]any{"<uuid7>": "018bcfe5-6800-7000-8000-000000000000", "<receipt>": "AQABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4fAYvP5WgAcACAAAAAAAAAAAGLz-VoAHAAgAAAAAAAAAP-3LqYdlQyEAt0ZW5hbnQtdGVzdMrxnmylJrq5RlkAjJsjbEw", "<sha256>": strings.Repeat("a", 64), "<ts>": float64(1700000000000), "<any>": nil}

func example(v any) (any, error) {
	switch v := v.(type) {
	case object:
		out := make(object, len(v))
		for k, item := range v {
			x, err := example(item)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			out[k] = x
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			x, err := example(item)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = x
		}
		return out, nil
	case string:
		if matcherToken.MatchString(v) {
			if x, ok := examples[v]; ok {
				return x, nil
			}
			return nil, fmt.Errorf("unknown matcher %s", v)
		}
	}
	return v, nil
}

func match(expected, actual any) bool {
	switch expected := expected.(type) {
	case object:
		got, ok := actual.(object)
		if !ok || len(expected) != len(got) {
			return false
		}
		for k, v := range expected {
			a, ok := got[k]
			if !ok || !match(v, a) {
				return false
			}
		}
		return true
	case []any:
		got, ok := actual.([]any)
		if !ok || len(expected) != len(got) {
			return false
		}
		for i, v := range expected {
			if !match(v, got[i]) {
				return false
			}
		}
		return true
	case string:
		if expected == "<any>" {
			return true
		}
		if expected == "<ts>" {
			n, ok := actual.(float64)
			return ok && n >= 0 && n < 1<<64 && n == float64(uint64(n))
		}
		if re := matcherPatterns[expected]; re != nil {
			s, ok := actual.(string)
			return ok && re.MatchString(s)
		}
		if matcherToken.MatchString(expected) {
			return false
		}
	}
	return reflect.DeepEqual(expected, actual)
}

func digest(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }

func fingerprint(blocks []any) string {
	var ids []string
	var text strings.Builder
	for _, raw := range blocks {
		b := raw.(object)
		switch b["type"] {
		case "tool_use":
			ids = append(ids, b["id"].(string))
		case "text":
			text.WriteString(b["text"].(string))
		}
	}
	if len(ids) > 0 {
		// The v1 encoder escapes U+2028 even with HTML escaping disabled.
		data, _ := json.Marshal(ids, jsontext.EscapeForHTML(false), jsontext.EscapeForJS(false))
		return digest(string(data))
	}
	chars := []rune(text.String())
	return digest(string(chars[:min(len(chars), 512)]))
}

func scope(input object) any {
	if input["session"] == nil {
		return nil
	}
	child, ok := input["child"].(string)
	if !ok {
		child = "main"
	}
	return digest(strings.Join([]string{input["tenant"].(string), input["group"].(string), input["principal"].(string), input["session"].(string), child}, "\x1f"))
}

func clip(text string, limit int) string {
	chars := []rune(text)
	if len(chars) <= limit {
		return text
	}
	return string(chars[:limit/2]) + string(chars[len(chars)-limit/2:])
}

// The wire schema checks act; classification itself stays fixture data.
func withoutToolAct(value any) any {
	want, ok := value.(object)
	if !ok {
		return value
	}
	out := maps.Clone(want)
	messages := slices.Clone(want["messages"].([]any))
	for i, raw := range messages {
		message := maps.Clone(raw.(object))
		blocks := slices.Clone(message["content"].([]any))
		for j, raw := range blocks {
			block := raw.(object)
			if block["type"] == "tool_use" {
				block = maps.Clone(block)
				delete(block, "act")
				blocks[j] = block
			}
		}
		message["content"] = blocks
		messages[i] = message
	}
	out["messages"] = messages
	return out
}

// Only project forms covered by the vectors; no gateway parsing or policy here.
func projection(input object) any {
	out := make(object)
	sizes := make(map[string]int)
	for _, k := range []string{"max_tokens", "thinking", "output_config"} {
		if v, ok := input[k]; ok {
			out[k] = v
		}
	}
	if raw, ok := input["tools"].([]any); ok {
		encoded, err := json.Marshal(raw)
		if err != nil {
			return nil
		}
		out["tools_chars"] = float64(utf8.RuneCount(encoded))
		tools := make([]any, 0, len(raw))
		for _, v := range raw {
			tools = append(tools, object{"name": v.(object)["name"]})
		}
		out["tools"] = tools
	}
	if raw, ok := input["system"].([]any); ok {
		system := make([]any, 0, len(raw))
		size := 0
		for _, v := range raw {
			b := v.(object)
			if b["type"] == "text" {
				size += utf8.RuneCountInString(b["text"].(string))
				system = append(system, object{"type": "text", "text": clip(b["text"].(string), 4000)})
			}
		}
		out["system"], out["system_chars"] = system, float64(size)
	}
	messages := make([]any, 0)
	source, ok := input["messages"].([]any)
	if !ok {
		return nil
	}
	for _, raw := range source {
		m, ok := raw.(object)
		if !ok {
			return nil
		}
		blocks := make([]any, 0)
		content := m["content"]
		if text, ok := content.(string); ok {
			content = []any{object{"type": "text", "text": text}}
		}
		items, ok := content.([]any)
		if !ok {
			return nil
		}
		for _, raw := range items {
			b, ok := raw.(object)
			if !ok {
				return nil
			}
			p := object{"type": b["type"]}
			switch b["type"] {
			case "text":
				p["text"] = b["text"]
			case "image":
			case "tool_use":
				p["id"], p["name"] = b["id"], b["name"]
				if args, ok := b["input"].(object); ok && m["role"] == "assistant" {
					encoded, err := json.Marshal(args)
					if err != nil {
						return nil
					}
					sizes["tool_use_chars"] += utf8.RuneCount(encoded)
				}
			case "tool_result":
				text, ok := b["content"].(string)
				if !ok {
					parts, valid := b["content"].([]any)
					if !valid {
						return nil
					}
					texts := []string{}
					for _, item := range parts {
						block, valid := item.(object)
						if !valid {
							return nil
						}
						if block["type"] == "text" {
							value, valid := block["text"].(string)
							if !valid {
								return nil
							}
							texts = append(texts, value)
						}
					}
					text = strings.Join(texts, "\n")
				}
				sizes["tool_result_chars"] += utf8.RuneCountInString(text)
				isError, present := b["is_error"]
				if !present {
					isError = false
				}
				p["tool_use_id"], p["is_error"], p["text"] = b["tool_use_id"], isError, clip(text, 8000)
			case "thinking", "redacted_thinking":
				if text, ok := b["thinking"].(string); ok && b["type"] == "thinking" && m["role"] == "assistant" {
					sizes["thinking_chars"] += utf8.RuneCountInString(text)
				}
				sig, ok := b["signature"].(string)
				if !ok && b["type"] == "redacted_thinking" {
					sig = b["data"].(string)
				}
				p["signature_sha256"] = digest(sig)
			default:
				continue
			}
			blocks = append(blocks, p)
		}
		messages = append(messages, object{"role": m["role"], "content": blocks})
	}
	out["messages"] = messages
	for key, size := range sizes {
		out[key] = float64(size)
	}
	return out
}

func checkVector(t *testing.T, kind string, row object) {
	t.Helper()
	t.Run(row["name"].(string), func(t *testing.T) {
		var got any
		want := row["expect"]
		switch kind {
		case "fingerprint":
			got = fingerprint(row["input"].([]any))
		case "scope":
			got = scope(row["input"].(object))
		case "projection":
			want = withoutToolAct(want)
			got = projection(row["input"].(object))
		case "receipt":
			got = receipt(row["input"].(object))
		}
		if !match(want, got) {
			t.Fatalf("%s vector mismatch", kind)
		}
	})
}

func TestWithoutToolActPreservesOpaqueConfig(t *testing.T) {
	block := object{"type": "tool_use", "act": "read", "id": "toolu_test", "name": "Check"}
	thinking := object{"type": "tool_use", "act": "original"}
	outputConfig := object{"nested": object{"type": "tool_use", "act": "original"}}
	original := object{
		"messages": []any{object{"role": "assistant", "content": []any{block}}},
		"thinking": thinking, "output_config": outputConfig,
	}
	want := object{
		"messages":      []any{object{"role": "assistant", "content": []any{object{"type": "tool_use", "id": "toolu_test", "name": "Check"}}}},
		"thinking":      object{"type": "tool_use", "act": "original"},
		"output_config": object{"nested": object{"type": "tool_use", "act": "original"}},
	}
	if got := withoutToolAct(original); !reflect.DeepEqual(got, want) || block["act"] != "read" {
		t.Fatalf("unexpected projection comparison value: %v", got)
	}
}

func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		want, got any
		ok        bool
	}{
		{"UUIDv7 hit", "<uuid7>", examples["<uuid7>"], true},
		{"UUID wrong version", "<uuid7>", "018bcfe5-6800-4000-8000-000000000000", false},
		{"receipt hit", "<receipt>", examples["<receipt>"], true},
		{"receipt short", "<receipt>", "a_b-c", false},
		{"receipt padded", "<receipt>", examples["<receipt>"].(string) + "=", false},
		{"receipt miss", "<receipt>", "a+b/c", false},
		{"sha hit", "<sha256>", strings.Repeat("f", 64), true},
		{"sha uppercase", "<sha256>", strings.Repeat("F", 64), false},
		{"timestamp hit", "<ts>", float64(1700000000000), true},
		{"timestamp fractional", "<ts>", 1.5, false},
		{"nested arrays", []any{[]any{object{"a": "<any>"}}}, []any{[]any{object{"a": nil}}}, true},
		{"extra key", object{"a": "<any>"}, object{"a": nil, "b": nil}, false},
		{"missing key", object{"a": "<any>"}, object{"b": nil}, false},
		{"unknown matcher", "<nope>", "<nope>", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := match(tc.want, tc.got); got != tc.ok {
				t.Fatalf("match(%v, %v) = %t, want %t", tc.want, tc.got, got, tc.ok)
			}
		})
	}
}

func validMAC(key string, data, signature []byte) bool {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(data)
	return hmac.Equal(mac.Sum(nil)[:len(signature)], signature)
}

func receipt(input object) any {
	raw, ok := input["receipt"].(string)
	if !ok || strings.ContainsAny(raw, "\r\n=") {
		return nil
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(data) < 91 || data[0] != 1 || data[73] == 0 || data[73] > 128 || len(data) != 90+int(data[73]) {
		return nil
	}
	end := len(data) - 16
	for _, c := range data[74:end] {
		if c >= 128 {
			return nil
		}
	}
	current, ok := input["current_key"].(string)
	if !ok {
		return nil
	}
	previous, hasPrevious := input["previous_key"].(string)
	if !validMAC(current, data[:end], data[end:]) && (!hasPrevious || !validMAC(previous, data[:end], data[end:])) {
		return nil
	}
	formatUUID := func(b []byte) string {
		id := hex.EncodeToString(b)
		return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
	}
	return object{"scope_hash": hex.EncodeToString(data[1:33]), "attempt_id": formatUUID(data[33:49]), "decision_id": formatUUID(data[49:65]), "seq": strconv.FormatUint(binary.BigEndian.Uint64(data[65:73]), 10), "tenant": string(data[74:end])}
}
