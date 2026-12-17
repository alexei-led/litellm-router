package contractfixtures

import (
	"path/filepath"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestCatalogBillingSchemaAgreement(t *testing.T) {
	c := schemas(t, filepath.Join("..", "..", "..", "..", "api"))
	for _, tc := range []struct {
		name, fields string
		valid        bool
	}{
		{"omitted", "", true},
		{"credits", `,"billing":"credits"`, true},
		{"plan with account", `,"billing":"plan","account":"mock-plan"`, true},
		{"plan without account", `,"billing":"plan"`, false},
		{"plan with null account", `,"billing":"plan","account":null`, false},
		{"unknown billing", `,"billing":"unknown"`, false},
		{"null billing", `,"billing":null`, false},
		{"empty billing", `,"billing":""`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"id":"mock-model","provider":"mock","gateway_model":"mock-group","efforts":{"low":{}}` + tc.fields + `}`)
			_, goErr := contract.Decode[contract.CatalogModel](raw)
			schemaErr := wire(c, "CatalogModel", decode(t, raw))
			if (goErr == nil) != tc.valid || (schemaErr == nil) != tc.valid {
				t.Fatalf("want valid=%v, Go error=%v, OpenAPI error=%v", tc.valid, goErr, schemaErr)
			}
		})
	}
}
