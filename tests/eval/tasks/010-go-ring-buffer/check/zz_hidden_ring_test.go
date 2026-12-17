package ring

import (
	"reflect"
	"testing"
)

func TestEmpty(t *testing.T) {
	r := New(3)
	if r.Len() != 0 || len(r.Items()) != 0 {
		t.Fatalf("new ring not empty")
	}
}

func TestPushAndEvict(t *testing.T) {
	r := New(3)
	if _, ok := r.Push(1); ok {
		t.Fatalf("unexpected eviction")
	}
	r.Push(2)
	r.Push(3)
	if got := r.Items(); !reflect.DeepEqual(got, []int{1, 2, 3}) {
		t.Fatalf("items = %v", got)
	}
	evicted, ok := r.Push(4)
	if !ok || evicted != 1 {
		t.Fatalf("evicted=%d ok=%v", evicted, ok)
	}
	if got := r.Items(); !reflect.DeepEqual(got, []int{2, 3, 4}) {
		t.Fatalf("items after wrap = %v", got)
	}
	if r.Len() != 3 {
		t.Fatalf("len = %d", r.Len())
	}
}

func TestItemsIsCopy(t *testing.T) {
	r := New(2)
	r.Push(7)
	r.Push(8)
	got := r.Items()
	got[0] = 99
	if again := r.Items(); !reflect.DeepEqual(again, []int{7, 8}) {
		t.Fatalf("Items aliases buffer: %v", again)
	}
}

func TestWrapTwice(t *testing.T) {
	r := New(2)
	r.Push(1)
	r.Push(2)
	r.Push(3)
	r.Push(4)
	if got := r.Items(); !reflect.DeepEqual(got, []int{3, 4}) {
		t.Fatalf("items = %v", got)
	}
}

func TestBadCapacity(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatalf("expected panic")
		}
	}()
	New(0)
}
