package protocol

import (
	"errors"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
)

func TestPatchVectors(t *testing.T) {
	vectors, err := fixture.LoadAs[[]fixture.PatchVector](t.Context(), "vectors/patch.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors {
		t.Run(vector.Name, func(t *testing.T) {
			_, err := checkedPatch([]contract.Patch{vector.Input})
			if (err == nil) != vector.Expect || (err != nil && !errors.Is(err, contract.ErrInvalidRequest)) {
				t.Fatalf("patch validation error = %v, want valid = %v", err, vector.Expect)
			}
		})
	}
}
