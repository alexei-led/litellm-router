package catalog

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"strings"
	"unicode"
)

var ErrInvalidCatalog = errors.New("invalid catalog")

type Fault struct {
	Path string
	Msg  string
}
type FaultError struct{ Faults []Fault }

func (e *FaultError) Unwrap() error { return ErrInvalidCatalog }
func (e *FaultError) Error() string {
	var b strings.Builder
	b.WriteString(ErrInvalidCatalog.Error())
	for _, f := range e.Faults {
		b.WriteString("; ")
		b.WriteString(strconv.Quote(f.Path))
		b.WriteString(": ")
		b.WriteString(f.Msg)
	}
	return b.String()
}

func at(path, key string) string {
	return string(jsontext.Pointer(path).AppendToken(key))
}

type decoder struct{ faults []Fault }

func (d *decoder) fault(path, msg string) { d.faults = append(d.faults, Fault{path, msg}) }

type object struct {
	d      *decoder
	path   string
	fields map[string]any
}

func (d *decoder) object(path string, value any) object {
	fields, ok := value.(map[string]any)
	if !ok {
		d.fault(path, "expected object")
	}
	return object{d, path, fields}
}

func (o object) take(key string) (any, bool) {
	v, ok := o.fields[key]
	delete(o.fields, key)
	return v, ok
}

func (o object) child(key string, required bool, f func(string, any)) {
	path := at(o.path, key)
	if v, ok := o.take(key); ok {
		f(path, v)
	} else if required && o.fields != nil {
		o.d.fault(path, "required")
	}
}

func (o object) finish() {
	for key := range o.fields {
		o.d.fault(at(o.path, key), "unknown key")
	}
}

type valueParser[T any] func(*decoder, string, any) T

func field[T any](o object, key string, required bool, dst *T, parse valueParser[T]) {
	o.child(key, required, func(path string, v any) { *dst = parse(o.d, path, v) })
}

func stringValue[T ~string](d *decoder, path string, v any) T {
	s, ok := v.(string)
	if !ok {
		d.fault(path, "expected string")
	}
	return T(s)
}

func identifier[T ~string](d *decoder, path string, v any) T {
	s, ok := v.(string)
	if !ok || s == "" || strings.ContainsFunc(s, unicode.IsSpace) {
		d.fault(path, "expected nonempty identifier without whitespace")
		return ""
	}
	return T(s)
}

func enumValue[T ~string](valid func(T) bool) valueParser[T] {
	return func(d *decoder, path string, v any) T {
		if s, ok := v.(string); ok && valid(T(s)) {
			return T(s)
		}
		d.fault(path, "invalid enum value")
		return ""
	}
}

func intValue(d *decoder, path string, v any) int {
	if n, ok := v.(json.Number); ok {
		if i, err := parseInteger(n.String()); err == nil {
			return i
		}
	}
	d.fault(path, "expected integer")
	return 0
}

// parseInteger handles a valid JSON number without floating-point rounding or
// allocating a string proportional to an untrusted exponent.
func parseInteger(s string) (int, error) {
	if !strings.ContainsAny(s, ".eE") {
		return strconv.Atoi(s)
	}
	s, negative := strings.CutPrefix(s, "-")
	significand, exponent := s, "0"
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		significand, exponent = s[:i], s[i+1:]
	}
	whole, fraction, _ := strings.Cut(significand, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return 0, nil
	}
	exp, err := strconv.Atoi(exponent)
	if err != nil {
		return 0, err
	}
	// Bound the shift before computing it or appending any zeroes.
	if exp < len(fraction)-len(digits) || exp > len(fraction)+strconv.IntSize {
		return 0, strconv.ErrRange
	}
	shift := exp - len(fraction)
	if shift < 0 {
		end := len(digits) + shift
		if len(strings.TrimRight(digits, "0")) > end {
			return 0, strconv.ErrSyntax
		}
		digits = digits[:end]
	} else {
		digits += strings.Repeat("0", shift)
	}
	if negative {
		digits = "-" + digits
	}
	return strconv.Atoi(digits)
}

func number(d *decoder, path string, v any) float64 {
	if n, ok := v.(json.Number); ok {
		if f, err := n.Float64(); err == nil {
			return f
		}
	}
	d.fault(path, "expected finite number")
	return 0
}

func boolean(d *decoder, path string, v any) bool {
	b, ok := v.(bool)
	if !ok {
		d.fault(path, "expected boolean")
	}
	return b
}

func checked[T any](parse valueParser[T], valid func(T) bool, msg string) valueParser[T] {
	return func(d *decoder, path string, v any) T {
		before := len(d.faults)
		x := parse(d, path, v)
		if len(d.faults) == before && !valid(x) {
			d.fault(path, msg)
		}
		return x
	}
}

func intRange(minimum, maximum int) valueParser[int] {
	return checked(intValue, func(v int) bool { return v >= minimum && v <= maximum }, "integer outside allowed range")
}
func probability(d *decoder, path string, v any) float64 {
	return checked(number, func(v float64) bool { return v >= 0 && v <= 1 }, "expected probability in [0, 1]")(d, path, v)
}
func nonnegative(d *decoder, path string, v any) float64 {
	return checked(number, func(v float64) bool { return v >= 0 }, "expected nonnegative number")(d, path, v)
}
func positive(d *decoder, path string, v any) float64 {
	return checked(number, func(v float64) bool { return v > 0 }, "expected positive number")(d, path, v)
}
func optional[T any](parse valueParser[T]) valueParser[*T] {
	return func(d *decoder, path string, v any) *T { x := parse(d, path, v); return &x }
}

func (d *decoder) list(path string, v any, f func(string, any)) {
	arr, ok := v.([]any)
	if !ok {
		d.fault(path, "expected array")
		return
	}
	for i, x := range arr {
		f(at(path, strconv.Itoa(i)), x)
	}
}
