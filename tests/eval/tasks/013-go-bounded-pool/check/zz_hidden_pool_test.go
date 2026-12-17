package pool

import (
	"errors"
	"testing"
	"testing/synctest"
)

func TestErrorsJoined(t *testing.T) {
	p := New(2)
	first := errors.New("first")
	second := errors.New("second")
	p.Go(func() error { return first })
	p.Go(func() error { return nil })
	p.Go(func() error { return second })
	err := p.Wait()
	if !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatalf("err = %v", err)
	}
}

func TestAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New(2)
		started := make(chan struct{}, 3)
		release := make(chan struct{})
		block := func() error {
			started <- struct{}{}
			<-release
			return nil
		}
		p.Go(block)
		p.Go(block)
		if p.TryGo(func() error { t.Error("ran past capacity"); return nil }) {
			t.Error("TryGo accepted past capacity")
		}
		returned := make(chan struct{})
		go func() {
			p.Go(block)
			close(returned)
		}()
		synctest.Wait()
		if got := len(started); got != 2 {
			t.Errorf("started %d, want 2", got)
		}
		select {
		case <-returned:
			t.Error("Go returned while full")
		default:
		}
		close(release)
		<-returned
		if err := p.Wait(); err != nil || len(started) != 3 {
			t.Fatalf("started %d, err %v", len(started), err)
		}
		marker := errors.New("accepted")
		if !p.TryGo(func() error { return marker }) {
			t.Fatal("TryGo rejected a free slot")
		}
		if err := p.Wait(); !errors.Is(err, marker) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestWaitEmpty(t *testing.T) {
	p := New(1)
	if err := p.Wait(); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestBadLimit(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatalf("expected panic")
		}
	}()
	New(0)
}
