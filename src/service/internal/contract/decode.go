package contract

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

var (
	ErrInvalidRequest = errors.New(string(ErrorInvalidRequest))
	ErrBadSignature   = errors.New(string(ErrorBadSignature))
	ErrUnavailable    = errors.New(string(ErrorUnavailable))
)

// ValidationError identifies the invalid JSON path without echoing input values.
type ValidationError struct{ Path, Problem string }

func (e *ValidationError) Error() string { return e.Path + ": " + e.Problem }
func (e *ValidationError) Unwrap() error { return ErrInvalidRequest }
func invalid(path, problem string) error {
	if path == "" {
		path = "$"
	}
	return &ValidationError{Path: path, Problem: problem}
}

// Nullable distinguishes an absent key (Present == false) from an explicit
// null (Present == true, Value == nil) and a present value.
type Nullable[T any] struct {
	Present bool
	Value   *T
}

func (n Nullable[T]) IsZero() bool                 { return !n.Present }
func (n Nullable[T]) MarshalJSON() ([]byte, error) { return json.Marshal(n.Value) }
func (n *Nullable[T]) UnmarshalJSON(data []byte) error {
	var value *T
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*n = Nullable[T]{Present: true, Value: value}
	return nil
}
func (n Nullable[T]) element() reflect.Type { return reflect.TypeFor[T]() }

type nullable interface{ element() reflect.Type }

// Decode validates the JSON shape before binding it. encoding/json alone
// does not distinguish a missing required key from a zero value or reject
// null for scalar fields. The shape pass also provides exact JSON paths.
func Decode[T any](data []byte) (T, error) {
	var value T
	if err := checkJSON(data, reflect.TypeFor[T]()); err != nil {
		return value, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&value); err != nil {
		var mismatch *json.UnmarshalTypeError
		if errors.As(err, &mismatch) {
			return value, invalid(mismatch.Field, "value does not fit the destination type")
		}
		return value, invalid("", "cannot bind JSON value")
	}
	return value, nil
}

// DecodeOpen checks strict JSON syntax and binds exact JSON member names.
// It allows unknown fields and does not enforce contract shape or wire tags.
func DecodeOpen[T any](data []byte) (T, error) {
	var value T
	if err := checkSyntax(data); err != nil {
		return value, err
	}
	if err := jsonv2.Unmarshal(data, &value); err != nil {
		return value, invalid("", "cannot bind JSON value")
	}
	return value, nil
}

func validate[T any](v T) error {
	data, err := json.Marshal(v)
	if err != nil {
		return invalid("", "cannot encode JSON value")
	}
	return checkJSON(data, reflect.TypeFor[T]())
}

func checkJSON(data []byte, t reflect.Type) error {
	// Reject duplicate members before v1 can merge two objects into one Go
	// struct while the generic map used for validation keeps only the last.
	if err := checkSyntax(data); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var value any
	if err := d.Decode(&value); err != nil {
		return invalid("", "invalid JSON")
	}
	return checkValue(value, t, "", "")
}

func member(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func index(path string, i int) string { return path + "[" + strconv.Itoa(i) + "]" }

// The JSON tags mark optional keys; wire tags mark null and the small set of
// scalar constraints not represented by the field's Go type.
func checkValue(v any, t reflect.Type, path, wire string) error {
	rules := strings.Split(wire, ",")
	allowNull := slices.Contains(rules, "null")
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if n, ok := reflect.Zero(t).Interface().(nullable); ok {
		t, allowNull = n.element(), true
	}
	if v == nil {
		if allowNull {
			return nil
		}
		return invalid(path, "null is not allowed")
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		if slices.Contains(rules, "object") {
			if _, ok := v.(map[string]any); !ok {
				return invalid(path, "expected an object")
			}
		}
		return nil
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[json.Unmarshaler]()) && !isOpen(t) {
		data, err := json.Marshal(v)
		if err != nil {
			return invalid(path, "cannot encode JSON value")
		}
		if err := json.Unmarshal(data, reflect.New(t).Interface()); err != nil {
			var detail *ValidationError
			if errors.As(err, &detail) && strings.HasPrefix(detail.Path, "[") {
				return invalid(path+detail.Path, detail.Problem)
			}
			return invalid(path, "invalid "+t.Name())
		}
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		fields, ok := v.(map[string]any)
		if !ok {
			return invalid(path, "expected an object")
		}
		if err := checkObject(fields, t, path); err != nil {
			return err
		}
		return checkObjectRules(fields, t, path)
	case reflect.Slice:
		array, ok := v.([]any)
		if !ok {
			return invalid(path, "expected an array")
		}
		for i, item := range array {
			if err := checkValue(item, t.Elem(), index(path, i), ""); err != nil {
				return err
			}
		}
	case reflect.Map:
		fields, ok := v.(map[string]any)
		if !ok {
			return invalid(path, "expected an object")
		}
		var keyRule, valueRule string
		switch wire {
		case "object-values":
			valueRule = "object"
		case "column-keys":
			keyRule = "activity-column"
		case "positive-column-values":
			keyRule, valueRule = "activity-column", "positive"
		}
		if t == reflect.TypeFor[CatalogRouteTable]() || t == reflect.TypeFor[CatalogActivityRouteTable]() {
			keyRule = "rated-tier"
		}
		for key, item := range fields {
			p := path + "[" + strconv.Quote(key) + "]"
			if err := checkValue(key, t.Key(), p, keyRule); err != nil {
				return err
			}
			if err := checkValue(item, t.Elem(), p, valueRule); err != nil {
				return err
			}
		}
	case reflect.String:
		text, ok := v.(string)
		if !ok {
			return invalid(path, "expected a string")
		}
		if err := checkString(text, t, path, rules); err != nil {
			return err
		}
	case reflect.Bool:
		if _, ok := v.(bool); !ok {
			return invalid(path, "expected a boolean")
		}
	case reflect.Int, reflect.Int64, reflect.Uint8, reflect.Uint32, reflect.Uint64, reflect.Float64:
		n, ok := v.(json.Number)
		if !ok {
			return invalid(path, "expected a number")
		}
		if err := checkNumber(n, t, path, rules); err != nil {
			return err
		}
	default:
		return invalid(path, "unsupported contract type")
	}
	return nil
}

func checkObject(fields map[string]any, t reflect.Type, path string) error {
	known := make(map[string]bool, t.NumField())
	for f := range t.Fields() {
		name, option, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		known[name] = true
		value, present := fields[name]
		p := member(path, name)
		if !present {
			if option != "omitzero" {
				return invalid(p, "required key is missing")
			}
			continue
		}
		if err := checkValue(value, f.Type, p, f.Tag.Get("wire")); err != nil {
			return err
		}
	}
	if !isOpen(t) {
		for name := range fields {
			if !known[name] {
				return invalid(member(path, name), "unknown key")
			}
		}
	}
	return nil
}

func isOpen(t reflect.Type) bool {
	return t == reflect.TypeFor[Catalog]() || t == reflect.TypeFor[CatalogModel]()
}

func checkString(text string, t reflect.Type, path string, rules []string) error {
	typed := reflect.ValueOf(text).Convert(t).Interface()
	if value, ok := typed.(interface{ IsValid() bool }); ok && !value.IsValid() {
		return invalid(path, "invalid enum value")
	}
	if t == reflect.TypeFor[CatalogName]() && !catalogName(text) {
		return invalid(path, "expected a nonempty identifier without whitespace")
	}
	for _, rule := range rules {
		var ok bool
		switch rule {
		case "uuid7":
			ok = uuid7(text)
		case "sha256":
			ok = lowerHex(text, 64, 64)
		case "failure-sig":
			ok = lowerHex(text, 1, 16)
		case "receipt":
			_, ok = DecodeReceiptEnvelope(text)
		case "rated-tier":
			ok = Tier(text).IsRated()
		case "activity-column":
			ok = Activity(text).IsColumn()
		default:
			continue
		}
		if !ok {
			return invalid(path, "invalid "+rule)
		}
	}
	return nil
}

func checkNumber(n json.Number, t reflect.Type, path string, rules []string) error {
	var value float64
	var err error
	switch t.Kind() {
	case reflect.Int, reflect.Int64:
		var x int64
		x, err = strconv.ParseInt(string(n), 10, t.Bits())
		value = float64(x)
	case reflect.Uint8, reflect.Uint32, reflect.Uint64:
		var x uint64
		x, err = strconv.ParseUint(string(n), 10, t.Bits())
		value = float64(x)
	case reflect.Float64:
		value, err = n.Float64()
	}
	if err != nil {
		return invalid(path, "number does not fit the destination type")
	}
	if t == reflect.TypeFor[Probability]() && (value < 0 || value > 1) {
		return invalid(path, "expected a probability in [0, 1]")
	}
	for _, rule := range rules {
		var ok bool
		switch rule {
		case "bit":
			ok = value == 0 || value == 1
		case "one":
			ok = value == 1
		case "positive":
			ok = value > 0
		case "rank":
			ok = value >= 0 && value <= 3
		case "half-rank":
			ok = value >= 0 && value <= 3 && value*2 == float64(int(value*2))
		case "discount":
			ok = value == 0 || value == 0.5
		default:
			continue
		}
		if !ok {
			return invalid(path, "invalid "+rule)
		}
	}
	return nil
}

func lowerHex(s string, minLen, maxLen int) bool {
	return len(s) >= minLen && len(s) <= maxLen && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	})
}
func uuid7(s string) bool {
	return len(s) == 36 && s[8] == '-' && s[13] == '-' && s[14] == '7' && s[18] == '-' &&
		strings.ContainsRune("89aAbB", rune(s[19])) && s[23] == '-' &&
		lowerHex(strings.ToLower(strings.ReplaceAll(s, "-", "")), 32, 32)
}

// DecodeReceiptEnvelope checks the canonical §7.5 envelope, not its MAC.
func DecodeReceiptEnvelope(text string) ([]byte, bool) {
	if len(text) < 122 || len(text) > 291 || strings.ContainsAny(text, "\r\n") {
		return nil, false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(text)
	if err != nil || len(b) < 91 || b[0] != 1 {
		return nil, false
	}
	n := int(b[73])
	if n < 1 || n > 128 || len(b) != 90+n {
		return nil, false
	}
	for _, c := range b[74 : 74+n] {
		if c >= 128 {
			return nil, false
		}
	}
	return b, true
}

func unmarshalTuple(data []byte, items ...any) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil || len(raw) != len(items) {
		return invalid("", fmt.Sprintf("expected a %d-element array", len(items)))
	}
	for i, item := range items {
		if bytes.Equal(raw[i], []byte("null")) && reflect.TypeOf(item).Elem().Kind() != reflect.Pointer {
			return invalid(index("", i), "null is not allowed")
		}
		if err := json.Unmarshal(raw[i], item); err != nil {
			return invalid(index("", i), "invalid tuple element")
		}
	}
	return nil
}

func unmarshalOpen(data []byte, dst any, extra *map[string]json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	known := make(map[string]json.RawMessage)
	for f := range reflect.TypeOf(dst).Elem().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if value, ok := fields[name]; name != "-" && ok {
			known[name] = value
			delete(fields, name)
		}
	}
	data, err := json.Marshal(known)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	*extra = fields
	return nil
}

func marshalOpen(src any, extra map[string]json.RawMessage) ([]byte, error) {
	data, err := json.Marshal(src)
	if err != nil || len(extra) == 0 {
		return data, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	for f := range reflect.TypeOf(src).Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if _, exists := extra[name]; name != "-" && exists {
			return nil, invalid(name, "extra key conflicts with a typed field")
		}
	}
	for name, value := range extra {
		fields[name] = value
	}
	return json.Marshal(fields)
}
