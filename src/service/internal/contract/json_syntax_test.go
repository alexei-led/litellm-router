package contract

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDecodeJSONTreeCatalogDiagnostics(t *testing.T) {
	var faults []ValidationError
	got, ok := DecodeJSONTree([]byte(`{"items":[{"a/b~":1e20,"a\/b~":2}],"text":"\ud800"}`), func(path, problem string) {
		faults = append(faults, ValidationError{Path: path, Problem: problem})
	})
	want := map[string]any{"items": []any{map[string]any{"a/b~": json.Number("1e20")}}, "text": "�"}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("decoded %#v (%t), want %#v", got, ok, want)
	}
	if want := []ValidationError{{Path: "/items/0/a~1b~0", Problem: "duplicate key"}}; !reflect.DeepEqual(faults, want) {
		t.Errorf("faults = %+v, want %+v", faults, want)
	}
}

func TestDecodeOpenStrictSyntax(t *testing.T) {
	type settings struct {
		Mode       string `json:"mode"`
		SSOEndedAt string `json:"sso_ended_at"`
	}
	got, err := DecodeOpen[settings]([]byte(`{"mode":"normal","extension":{"known":true},"sso_ended_at":"current","SSO_ENDED_AT":"ignored"}`))
	if err != nil || got.Mode != "normal" || got.SSOEndedAt != "current" {
		t.Fatalf("open settings = %+v, %v", got, err)
	}
	for _, data := range []string{
		`{"mode":"normal","mode":"other"}`,
		`{"extension":{"k":1,"k":2}}`,
		`{"mode":"\ud800"}`,
		`{} {}`,
	} {
		if _, err := DecodeOpen[settings]([]byte(data)); err == nil {
			t.Errorf("accepted invalid settings %s", data)
		}
	}
}
