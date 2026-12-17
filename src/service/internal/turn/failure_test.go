package turn_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

// Port of claude-model-router/test/facts.test.mjs:81,104,197 (failure match,
// whole diagnostic, and lookback), plus UTF-16 hash vectors. Golden digests
// come from the native lib/facts.mjs signatureOf via _briefs/reports/fnv-sig.mjs,
// with the native textOf reminder removal and trim applied to its input.
func TestFailureSignatures(t *testing.T) {
	const login = "not ok 1 - login\n  error: 'unauthorized'"
	diagnostic := func(name, detail string) string { return "not ok 1 - " + name + "\n  error: '" + detail + "'" }
	for _, tt := range []struct {
		name, first, second string
		repeated            bool
		signature           string
	}{
		{"same", "Example failed", "Example failed", true, "ef650ada23c1a16e"},
		{"BMP", "é", "é", true, "af64644c8602d3a4"},
		{"astral", "😀", "😀", true, "e5e45a0a241b88d8"},
		{"mixed UTF-16", "a😀é", "a😀é", true, "72ab65fb746f6210"},
		{"unpadded", "10", "10", true, "7f89207b4ba08a4"},
		{"stack", login + "\n  at login (test/login.mjs:12:4)", login + "\n  at login (test/login.mjs:40:9)", true, "d00014d7d91a6a37"},
		{"stack without column", login + "\n  AT login (test/login.MJS:12)", login + "\n  AT login (test/login.MJS:40)", true, "c1601bda1a741597"},
		{"location", login + "\n  location: 'test/login.mjs:12:4'", login + "\n  location: 'test/login.mjs:40:9'", true, "f3bd8e696539385d"},
		{"TAP duration", login + "\n  duration_ms: 12.3\n# duration_ms 20.4", login + "\n  duration_ms: 45.6\n# duration_ms 60.7", true, "5a403ddbf2010c2c"},
		{"ANSI", login, "\x1b[31m" + login + "\x1b[0m", true, "c70112e5895548a3"},
		{"Jest duration", "✕ login (12 ms)\nError: unauthorized", "✕ login (45 ms)\nError: unauthorized", true, "782bde24db903af1"},
		{"line endings", "Error: unauthorized\n  at login\nagain", "Error: unauthorized\r\n  at login\ragain", true, "4e3059082020684b"},
		{"trim", login, "\uFEFF\t" + login + "\u00A0", true, "c70112e5895548a3"},
		{"Unicode line boundaries", "Header\u2028duration_ms: 12.3\u2029# duration_ms 20.4\u2028Done", "Header\u2028duration_ms: 45.6\u2029# duration_ms 60.7\u2028Done", true, "877eefdc053f9018"},
		{"inline reminder", login, login + "<system-reminder>hide\nthis</system-reminder>", true, "c70112e5895548a3"},
		{"different stack files", login + "\n  at login (test/login.mjs:12:4)", login + "\n  at login (test/other.mjs:12:4)", false, ""},
		{"different tests", login, diagnostic("logout", "unauthorized"), false, ""},
		{"numeric test names", diagnostic("case_1", "unauthorized"), diagnostic("case_2", "unauthorized"), false, ""},
		{"case-sensitive test names", diagnostic("Login", "unauthorized"), login, false, ""},
		{"numeric error values", diagnostic("login", "expected 200 got 401"), diagnostic("login", "expected 200 got 403"), false, ""},
		{"different after a long prefix", strings.Repeat("common output ", 100) + login, strings.Repeat("common output ", 100) + diagnostic("logout", "unauthorized"), false, ""},
		{"different ports", "Error: refused example.test:8080", "Error: refused example.test:9090", false, ""},
		{"line numbers in names", diagnostic("line 1", "unauthorized"), diagnostic("line 2", "unauthorized"), false, ""},
		{"positions in names", diagnostic("fails at line 12", "unauthorized"), diagnostic("fails at line 40", "unauthorized"), false, ""},
		{"positions in error values", diagnostic("login", "expected at line 12"), diagnostic("login", "expected at line 40"), false, ""},
		{"source positions in error values", diagnostic("login", "expected file.js:12:4"), diagnostic("login", "expected file.js:40:9"), false, ""},
		{"whitespace in error values", diagnostic("login", `expected "a  b"`), diagnostic("login", `expected "a b"`), false, ""},
		{"whitespace in test names", diagnostic("a  b", "unauthorized"), diagnostic("a b", "unauthorized"), false, ""},
		{"timings in error values", "Error: expected (12 ms)", "Error: expected (45 ms)", false, ""},
		{"empty", "", "", false, ""},
		{"reminder only", "<system-reminder>first</system-reminder>", "<system-reminder>second</system-reminder>", false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := conversation(run("a"), user(result("a", tt.first, true)), assistant(tool("edit", "Edit", protocol.ActCode)), run("b"), user(result("b", tt.second, true)))
			got, ok := turn.RepeatedFailure(v)
			if ok != tt.repeated || ok && (got.Index != 4 || got.Signature != tt.signature) {
				t.Errorf("repeat = %+v, %v; want repeated=%v (signature %q)", got, ok, tt.repeated, tt.signature)
			}
		})
	}
}

func TestFailureLookback(t *testing.T) {
	for _, tt := range []struct {
		extra int
		want  bool
	}{{36, true}, {37, false}, {41, false}} {
		t.Run(fmt.Sprint(tt.extra), func(t *testing.T) {
			v := conversation(user(text("Fix")), run("a"), failed("a"), assistant(tool("edit", "Edit", protocol.ActCode)), user(result("edit", "ok", false)), run("b"), failed("b"))
			for range tt.extra {
				v.Messages = append(v.Messages, assistant(text("Waiting")))
			}
			got, ok := turn.RepeatedFailure(v)
			if ok != tt.want || ok && got.Index != 6 {
				t.Errorf("repeat = %+v, %v; want repeated=%v at index 6", got, ok, tt.want)
			}
		})
	}
}

// Port of the call-order cases in claude-model-router/test/facts.test.mjs:295,331.
func TestFailureCallOrder(t *testing.T) {
	code := tool("edit", "Edit", protocol.ActCode)
	docs := tool("edit", "Edit", protocol.ActDocs)
	a, b := tool("a", "Bash", protocol.ActOps), tool("b", "Bash", protocol.ActOps)
	for _, tt := range []struct {
		name  string
		v     protocol.TurnView
		index int
	}{
		{"rerun without edit", conversation(run("a"), failed("a"), run("b"), failed("b")), -1},
		{"read between calls", conversation(run("a"), failed("a"), assistant(tool("read", "Bash", protocol.ActRead)), run("b"), failed("b")), -1},
		{"ops between calls, including shell writes", conversation(run("a"), failed("a"), assistant(tool("cmd", "Bash", protocol.ActOps)), run("b"), failed("b")), -1},
		{"edit before retry in same step", conversation(run("a"), failed("a"), assistant(docs, b), failed("b")), 3},
		{"edit after retry in same step", conversation(run("a"), failed("a"), assistant(b, code), failed("b")), -1},
		{"edit after first failing call", conversation(assistant(a, code), failed("a"), run("b"), failed("b")), 3},
		{"failed edit still an attempt", conversation(run("a"), failed("a"), assistant(code), user(result("edit", "could not edit", true)), run("b"), failed("b")), 5},
		{"failing edits are not an intervening fix", conversation(assistant(code), failed("edit"), assistant(docs), failed("edit")), -1},
		{"parallel failing edits", conversation(assistant(tool("a", "Edit", protocol.ActCode), tool("b", "Write", protocol.ActCode)), user(result("a", "Example failed", true), result("b", "Example failed", true))), -1},
		{"edit before both calls", conversation(assistant(code, a, b), user(result("a", "Example failed", true), result("b", "Example failed", true))), -1},
		{"edit between calls", conversation(assistant(a, code, b), user(result("a", "Example failed", true), result("b", "Example failed", true))), 1},
		{"second edit between calls", conversation(assistant(tool("e1", "Write", protocol.ActDocs), a, code, b), user(result("a", "Example failed", true), result("b", "Example failed", true))), 1},
		{"same step reversed results", conversation(assistant(a, code, b), user(result("b", "Example failed", true), result("a", "Example failed", true))), -1},
		{"nearest assistant wins", conversation(assistant(a, code), assistant(text("No call")), failed("a"), run("b"), failed("b")), -1},
		{"error before any caller", conversation(failed("a"), assistant(code), run("b"), failed("b")), 3},
		{"success does not repeat", conversation(run("a"), failed("a"), assistant(code), run("b"), user(result("b", "Example failed", false))), -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := turn.RepeatedFailure(tt.v)
			if ok != (tt.index >= 0) || ok && got.Index != tt.index {
				t.Errorf("repeat = %+v, %v, want index %d (-1 means no repeat)", got, ok, tt.index)
			}
		})
	}
}

func TestLatestFailureWins(t *testing.T) {
	const different = "a😀é"
	edit := assistant(tool("edit", "Edit", protocol.ActCode))
	v := conversation(run("a"), failed("a"), edit, run("b"), failed("b"), run("b2"), failed("b2"), run("c"), user(result("c", different, true)), edit, run("d"), user(result("d", different, true)))
	for _, tt := range []struct {
		end, index int
		sig        string
	}{{5, 4, "ef650ada23c1a16e"}, {7, 6, "ef650ada23c1a16e"}, {12, 11, "72ab65fb746f6210"}} {
		got, ok := turn.RepeatedFailure(conversation(v.Messages[:tt.end]...))
		if !ok || got.Index != tt.index || got.Signature != tt.sig {
			t.Errorf("end %d: repeat = %+v, %v, want %s at index %d", tt.end, got, ok, tt.sig, tt.index)
		}
	}
}

func tool(id, name string, act protocol.Act) protocol.Part {
	return protocol.Part{Kind: protocol.KindToolUse, ToolUseID: id, ToolName: name, Act: act}
}
func run(id string) protocol.Message    { return assistant(tool(id, "Bash", protocol.ActOps)) }
func failed(id string) protocol.Message { return user(result(id, "Example failed", true)) }
