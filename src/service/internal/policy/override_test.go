package policy

import (
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

func TestTableOverride(t *testing.T) {
	for _, tc := range []struct {
		name, alias, text, keyword string
		pin                        bool
	}{
		{"pin", "router/pin-high", "nothink hello", "", true},
		{"ordinary", "router/auto-cost", "hello", "", false},
		{"keyword", "router/auto", "NoThink hello", "NoThink", false},
		{"unknown tier", "router/pin-other", "hello", "", false},
		{"not a prefix", "router/auto", "hello nothink", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{RequestedModel: tc.alias, View: protocol.TurnView{Messages: []protocol.Message{{Role: "user", Ordinal: 3, Parts: []protocol.Part{{Kind: protocol.KindText, Text: tc.text}}}}}}
			pin, keyword := TableOverride(in)
			if pin != tc.pin || value(keyword).Keyword != tc.keyword || keyword != nil && keyword.Ordinal != 3 {
				t.Fatalf("pin=%t, keyword=%+v", pin, keyword)
			}
		})
	}
}
