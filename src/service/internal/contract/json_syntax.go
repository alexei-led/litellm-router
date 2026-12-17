package contract

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"strconv"
	"unicode/utf8"
)

// scanJSON reads one complete JSON value. The default path uses the strict
// decoder's whole-value scan; catalog diagnostics need to visit every token.
func scanJSON(data []byte, visit func(*jsontext.Decoder) bool, options ...jsontext.Options) (complete, trailing bool) {
	d := jsontext.NewDecoder(bytes.NewReader(data), options...)
	if visit == nil {
		if _, err := d.ReadValue(); err != nil {
			return false, false
		}
	} else if !visit(d) {
		return false, false
	}
	_, err := d.ReadToken()
	return true, err != io.EOF
}

func checkSyntax(data []byte) error {
	complete, trailing := scanJSON(data, nil)
	if !complete {
		return invalid("", "invalid JSON or duplicate key")
	}
	if trailing {
		return invalid("", "trailing data")
	}
	return nil
}

// DecodeJSONTree reads a JSON tree for catalog validation, keeping number
// spellings and reporting duplicate members in JSON Pointer form. Duplicates
// retain the first value so field validation can report other faults as well.
func DecodeJSONTree(data []byte, fault func(path, problem string)) (any, bool) {
	if !utf8.Valid(data) {
		fault("", "invalid UTF-8")
		return nil, false
	}
	var value any
	complete, trailing := scanJSON(data, func(d *jsontext.Decoder) bool {
		var ok bool
		value, ok = readJSONTree(d, data, "", 0, fault)
		return ok
	}, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)) // Preserve catalog handling of escaped surrogate code points.
	if trailing {
		fault("", "trailing JSON")
		return nil, false
	}
	return value, complete
}

// treeMore distinguishes a failed close from a failed member read. Keep the
// catalog's original closing-delimiter and unexpected-EOF fault paths.
func treeMore(d *jsontext.Decoder, data []byte) bool {
	remaining := bytes.TrimLeft(data[d.InputOffset():], " \t\r\n")
	return len(remaining) > 0 && remaining[0] != '}' && remaining[0] != ']'
}

func readJSONTree(d *jsontext.Decoder, data []byte, path string, depth int, fault func(string, string)) (any, bool) {
	if depth > 64 {
		fault(path, "JSON nesting is too deep (limit 64)")
		return nil, false
	}
	token, err := d.ReadToken()
	if err != nil {
		fault(path, "invalid JSON")
		return nil, false
	}
	switch token.Kind() {
	case '{':
		obj := make(map[string]any)
		for treeMore(d, data) {
			key, err := d.ReadToken()
			if err != nil {
				fault(path, "invalid JSON object member")
				return nil, false
			}
			name := key.String()
			child := string(jsontext.Pointer(path).AppendToken(name))
			value, ok := readJSONTree(d, data, child, depth+1, fault)
			if !ok {
				return nil, false
			}
			if _, exists := obj[name]; exists {
				fault(child, "duplicate key")
				continue
			}
			obj[name] = value
		}
		if _, err := d.ReadToken(); err != nil {
			fault(path, "invalid JSON object")
			return nil, false
		}
		return obj, true
	case '[':
		arr := []any{}
		for treeMore(d, data) {
			value, ok := readJSONTree(d, data, string(jsontext.Pointer(path).AppendToken(strconv.Itoa(len(arr)))), depth+1, fault)
			if !ok {
				return nil, false
			}
			arr = append(arr, value)
		}
		if _, err := d.ReadToken(); err != nil {
			fault(path, "invalid JSON array")
			return nil, false
		}
		return arr, true
	case '"':
		return token.String(), true
	case '0':
		return json.Number(token.String()), true
	case 't', 'f':
		return token.Bool(), true
	default:
		return nil, true
	}
}
