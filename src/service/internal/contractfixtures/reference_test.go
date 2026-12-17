package contractfixtures

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
)

func TestReceiptReference(t *testing.T) {
	data := make([]byte, 75)
	data[0] = 1
	for i := range 64 {
		data[i+1] = byte(i)
	}
	data[73], data[74] = 1, 't'
	binary.BigEndian.PutUint64(data[65:73], ^uint64(0))
	mac := hmac.New(sha256.New, []byte("old"))
	mac.Write(data)
	encoded := base64.RawURLEncoding.EncodeToString(append(data, mac.Sum(nil)[:16]...))
	input := object{"receipt": encoded, "current_key": "new", "previous_key": "old"}
	want := object{"scope_hash": hex.EncodeToString(data[1:33]), "attempt_id": "20212223-2425-2627-2829-2a2b2c2d2e2f", "decision_id": "30313233-3435-3637-3839-3a3b3c3d3e3f", "tenant": "t", "seq": "18446744073709551615"}
	if !match(want, receipt(input)) {
		t.Fatal("previous key or decoded fields incorrect")
	}
	for _, tc := range []struct{ name, value, previous string }{
		{"padding", encoded + "=", "old"}, {"newline", encoded + "\n", "old"}, {"bad base64", "!" + encoded[1:], "old"},
		{"short", encoded[:len(encoded)-2], "old"}, {"bad MAC", encoded, "wrong"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if receipt(object{"receipt": tc.value, "current_key": "new", "previous_key": tc.previous}) != nil {
				t.Fatal("accepted invalid receipt")
			}
		})
	}
	if receipt(object{"receipt": encoded, "current_key": "old"}) == nil {
		t.Fatal("current key rejected")
	}
}

func TestProjectionReferenceShapes(t *testing.T) {
	project := func(content any) any {
		return projection(object{"messages": []any{object{"role": "user", "content": content}}})
	}
	text := project("hello").(object)["messages"].([]any)[0].(object)["content"].([]any)[0].(object)
	if text["text"] != "hello" {
		t.Fatal(text)
	}
	result := project([]any{object{"type": "tool_result", "tool_use_id": "t", "content": []any{object{"type": "text", "text": "a"}, object{"type": "image"}, object{"type": "text", "text": "b"}}}}).(object)["messages"].([]any)[0].(object)["content"].([]any)[0].(object)
	if result["text"] != "a\nb" || result["is_error"] != false {
		t.Fatal(result)
	}
	if project(float64(1)) != nil {
		t.Fatal("malformed content accepted")
	}
	result = project([]any{object{"type": "tool_result", "tool_use_id": "t", "content": []any{object{"type": "text", "text": strings.Repeat("a", 8000)}, object{"type": "text", "text": "z"}}}}).(object)["messages"].([]any)[0].(object)["content"].([]any)[0].(object)
	if len(result["text"].(string)) != 8000 || !strings.HasSuffix(result["text"].(string), "z") {
		t.Fatal("joining must precede clipping")
	}
}

func TestHTTPReferencePrecedence(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api")
	c := schemas(t, root)
	load := func(name string) object {
		return decode(t, read(t, filepath.Join(root, "fixtures", "http", name+".json"))).(object)
	}
	f := load("valid-signature")
	req := f["request"].(object)
	headers := req["headers"].(object)
	headers["x-router-contract"] = "1"
	req["body_size"] = float64((8 << 20) + 1)
	if status, _ := httpReference(c, f); status != 413 {
		t.Fatal(status)
	}
	delete(req, "body_size")
	headers["x-router-sig"] = "bad"
	if status, _ := httpReference(c, f); status != 409 {
		t.Fatal(status)
	}
	headers["x-router-contract"] = "2"
	req["body"] = "{"
	f["redis"] = "down"
	if status, _ := httpReference(c, f); status != 401 {
		t.Fatal(status)
	}
	f = load("malformed-json")
	f["redis"] = "down"
	if status, _ := httpReference(c, f); status != 400 {
		t.Fatal(status)
	}
}

func TestRemovedRouteReason(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api")
	c := schemas(t, root)
	location := wireURL + "#/components/schemas/RouteReply/properties/reason"
	if err := validate(c, location, "new_ask"); err != nil {
		t.Fatal(err)
	}
	if err := validate(c, location, "not_routed_protocol"); err == nil {
		t.Fatal("removed reason accepted")
	}
}
