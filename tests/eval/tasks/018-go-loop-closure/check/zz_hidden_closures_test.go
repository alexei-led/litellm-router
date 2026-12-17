package closures

import "testing"

func TestNoClosures(t *testing.T) {
	if got := MakeClosures(0); len(got) != 0 {
		t.Fatalf("len = %d", len(got))
	}
}

func TestDistinctIndices(t *testing.T) {
	funcs := MakeClosures(5)
	for want, fn := range funcs {
		if got := fn(); got != want {
			t.Fatalf("closure %d returned %d", want, got)
		}
	}
}

func TestCallableLaterInAnyOrder(t *testing.T) {
	funcs := MakeClosures(4)
	order := []int{3, 0, 2, 1}
	for _, idx := range order {
		if got := funcs[idx](); got != idx {
			t.Fatalf("closure %d returned %d", idx, got)
		}
	}
}
