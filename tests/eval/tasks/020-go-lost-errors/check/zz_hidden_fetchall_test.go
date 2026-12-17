package fetchall

import (
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestAllErrors(t *testing.T) {
	a := errors.New("a")
	b := errors.New("b")
	c := errors.New("c")
	var ran int32
	err := FetchAll([]func() error{
		func() error { atomic.AddInt32(&ran, 1); return a },
		func() error { atomic.AddInt32(&ran, 1); return nil },
		func() error { atomic.AddInt32(&ran, 1); return b },
		func() error { atomic.AddInt32(&ran, 1); return c },
	})
	if !errors.Is(err, a) || !errors.Is(err, b) || !errors.Is(err, c) {
		t.Fatalf("missing errors: %v", err)
	}
	if ran != 4 {
		t.Fatalf("ran = %d", ran)
	}
}

func TestConcurrentExecution(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const callbacks = 3
		started := make(chan struct{}, callbacks)
		release := make(chan struct{})
		fn := func() error {
			started <- struct{}{}
			<-release
			return nil
		}
		done := make(chan error, 1)
		go func() { done <- FetchAll([]func() error{fn, fn, fn}) }()
		deadline := time.After(time.Second)
		for range callbacks {
			select {
			case <-started:
			case <-deadline:
				close(release)
				t.Fatal("callbacks did not all start before any callback finished")
			}
		}
		close(release)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatal("FetchAll did not return after all callbacks finished")
		}
	})
}

func TestNoErrors(t *testing.T) {
	if err := FetchAll([]func() error{func() error { return nil }, func() error { return nil }}); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestEmpty(t *testing.T) {
	if err := FetchAll(nil); err != nil {
		t.Fatalf("err = %v", err)
	}
}
