package contract_test

import (
	"fmt"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestInputSizeWireValidation(t *testing.T) {
	for _, key := range []string{"tools_chars", "system_chars", "tool_result_chars", "tool_use_chars", "thinking_chars"} {
		for _, tc := range []struct {
			value string
			valid bool
		}{
			{"0", true}, {"2147483647", true}, {"-1", false}, {"2147483648", false},
			{"null", false}, {"true", false}, {"1.5", false}, {"3.0", false}, {"1e3", false}, {`"3"`, false},
		} {
			t.Run(key+"/"+tc.value, func(t *testing.T) {
				raw := fmt.Sprintf(`{"messages":[],"max_tokens":32,%q:%s}`, key, tc.value)
				_, err := contract.Decode[contract.Projection]([]byte(raw))
				if (err == nil) != tc.valid {
					t.Fatalf("value %s: %v", tc.value, err)
				}
			})
		}
	}
	if _, err := contract.Decode[contract.Projection]([]byte(`{"messages":[],"max_tokens":32}`)); err != nil {
		t.Fatal(err)
	}
}
