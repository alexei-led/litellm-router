package contract

import (
	"encoding/json"
	"testing"
)

func TestCatalogModelJSONPreservesExtraFields(t *testing.T) {
	input := `{"id":"example","gateway_model":"gateway","provider":"test","efforts":{},"extension":{"enabled":true}}`
	var model CatalogModel
	if err := json.Unmarshal([]byte(input), &model); err != nil {
		t.Fatal(err)
	}
	if model.ID != "example" || string(model.Extra["extension"]) != `{"enabled":true}` {
		t.Fatalf("model = %+v, want typed ID and extension", model)
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if string(roundTrip["id"]) != `"example"` || string(roundTrip["extension"]) != `{"enabled":true}` {
		t.Fatalf("round trip = %s, want ID and extension", encoded)
	}
}

func TestCatalogModelJSONRejectsConflictingExtra(t *testing.T) {
	model := CatalogModel{ID: "example", Extra: map[string]json.RawMessage{"id": json.RawMessage(`"other"`)}}
	if encoded, err := json.Marshal(model); err == nil {
		t.Fatalf("marshal = %s, want error for conflicting ID", encoded)
	}
}
