package fetchall

import (
	"errors"
	"testing"
)

func TestSingleError(t *testing.T) {
	boom := errors.New("boom")
	if err := FetchAll([]func() error{func() error { return boom }}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestMoreThanOneError(t *testing.T) {
	a, b := errors.New("a"), errors.New("b")
	err := FetchAll([]func() error{func() error { return a }, func() error { return b }})
	if !errors.Is(err, a) || !errors.Is(err, b) {
		t.Fatalf("missing errors: %v", err)
	}
}
