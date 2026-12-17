package closures

import "testing"

func TestEachClosureKeepsItsIndex(t *testing.T) {
	funcs := MakeClosures(3)
	for want, fn := range funcs {
		if got := fn(); got != want {
			t.Fatalf("closure %d returned %d", want, got)
		}
	}
}
