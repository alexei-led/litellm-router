package protocol

import (
	"encoding/json"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestExplicitRequestEffortBindsExactName(t *testing.T) {
	for _, tc := range []struct {
		body string
		want contract.Effort
	}{
		{`{"EFFORT":"high"}`, ""},
		{`{"effort":"low","EFFORT":"high","vendor_option":true}`, "low"},
	} {
		view := TurnView{OutputConfig: json.RawMessage(tc.body)}
		if got := view.ExplicitRequestEffort(); got != tc.want {
			t.Errorf("effort for %s = %q, want %q", tc.body, got, tc.want)
		}
	}
}
