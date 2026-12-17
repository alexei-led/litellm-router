package fixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"regexp"
)

var (
	matcherToken   = regexp.MustCompile(`^<[A-Za-z0-9_-]+>$`)
	uuid7Pattern   = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	receiptPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{122,291}$`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Match compares JSON with the expected-side matchers in fixtures/README.md.
func Match(expected, actual any) error { return compare(expected, actual, true) }

func compare(expected, actual any, matchers bool) error {
	e, err := parsed(expected)
	if err != nil {
		return fmt.Errorf("expected: %w", err)
	}
	a, err := parsed(actual)
	if err != nil {
		return fmt.Errorf("actual: %w", err)
	}
	if matchers {
		if err := walkMatchers(e, "$", nil); err != nil {
			return err
		}
	}
	return matchValue(e, a, "$", matchers)
}

func parsed(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var result any
	if err := d.Decode(&result); err != nil {
		return nil, err
	}
	return result, nil
}

func matchValue(e, a any, path string, matchers bool) error {
	fail := func(message string) error { return fmt.Errorf("%s: %s", path, message) }
	switch e := e.(type) {
	case map[string]any:
		got, ok := a.(map[string]any)
		if !ok {
			return fail("expected an object")
		}
		for k, want := range e {
			v, ok := got[k]
			if !ok {
				return fmt.Errorf("%s.%s: missing key", path, k)
			}
			if err := matchValue(want, v, path+"."+k, matchers); err != nil {
				return err
			}
		}
		if len(e) != len(got) {
			return fail("unexpected keys")
		}
		return nil
	case []any:
		got, ok := a.([]any)
		if !ok || len(e) != len(got) {
			return fail("array length or type differs")
		}
		for i, want := range e {
			if err := matchValue(want, got[i], fmt.Sprintf("%s[%d]", path, i), matchers); err != nil {
				return err
			}
		}
		return nil
	case json.Number:
		if n, ok := a.(json.Number); ok {
			x, xok := new(big.Rat).SetString(string(e))
			y, yok := new(big.Rat).SetString(string(n))
			if xok && yok && x.Cmp(y) == 0 {
				return nil
			}
		}
	case string:
		if matchers && matcherToken.MatchString(e) {
			ok := false
			text, isString := a.(string)
			switch e {
			case "<any>":
				return nil
			case "<uuid7>":
				ok = isString && uuid7Pattern.MatchString(text)
			case "<receipt>":
				ok = isString && receiptPattern.MatchString(text)
			case "<sha256>":
				ok = isString && sha256Pattern.MatchString(text)
			case "<ts>":
				if n, okNum := a.(json.Number); okNum {
					x, valid := new(big.Rat).SetString(string(n))
					ok = valid && x.IsInt() && x.Num().IsUint64()
				}
			}
			if ok {
				return nil
			}
			return fail("does not match " + e)
		}
		if e == a {
			return nil
		}
	default:
		if reflect.DeepEqual(e, a) {
			return nil
		}
	}
	return fail("values differ")
}

func checkMatchers(value any) error {
	v, err := parsed(value)
	if err != nil {
		return err
	}
	return walkMatchers(v, "$", nil)
}

// walkMatchers validates tokens and optionally substitutes schema examples.
func walkMatchers(v any, path string, replace func(string) any) error {
	_, err := replaceMatchers(v, path, replace)
	return err
}

func replaceMatchers(v any, path string, replace func(string) any) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		for key, item := range x {
			next, err := replaceMatchers(item, path+"."+key, replace)
			if err != nil {
				return nil, err
			}
			x[key] = next
		}
	case []any:
		for i, item := range x {
			next, err := replaceMatchers(item, fmt.Sprintf("%s[%d]", path, i), replace)
			if err != nil {
				return nil, err
			}
			x[i] = next
		}
	case string:
		if !matcherToken.MatchString(x) {
			break
		}
		switch x {
		case "<any>", "<ts>", "<uuid7>", "<receipt>", "<sha256>":
			if replace != nil {
				return replace(x), nil
			}
		default:
			return nil, fmt.Errorf("%s: unknown matcher %s", path, x)
		}
	}
	return v, nil
}
