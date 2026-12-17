package catalog_test

import (
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestAliasForGroup(t *testing.T) {
	c := parse(t, []byte(minimal))
	for _, tc := range []struct {
		group, alias contract.CatalogName
	}{
		{"g1", "small"},
		{"g2", "big"},
		{"router/auto", ""}, // A request alias is not a gateway group.
		{"small", ""},       // A catalog alias is not a gateway group either.
		{"", ""},
	} {
		got, ok := c.AliasForGroup(tc.group)
		if got != tc.alias || ok != (tc.alias != "") {
			t.Errorf("AliasForGroup(%q) = (%q, %v), want alias %q", tc.group, got, ok, tc.alias)
		}
	}
}

func TestConfiguredAliasDefault(t *testing.T) {
	c := parse(t, []byte(extra(`"mode":"quality"`)))
	if group, ok := c.AliasDefault("router/auto"); !ok || group != "g1" {
		t.Fatalf("legacy alias default = %q, %v", group, ok)
	}
	c = parse(t, []byte(strings.Replace(minimal, `"router/auto"`, `"gateway/team/auto"`, 1)))
	if group, ok := c.AliasDefault("gateway/team/auto"); !ok || group != "g1" {
		t.Fatalf("configured alias default = %q, %v", group, ok)
	}
}

func TestModeForRequest(t *testing.T) {
	c := parse(t, []byte(extra(`"mode":"quality"`)))
	for _, tc := range []struct {
		requested  string
		mode, want contract.Mode
	}{
		{"router/auto-cost", contract.ModeQuality, contract.ModeCost},
		{"router/auto-quality", contract.ModeCost, contract.ModeQuality},
		{"gateway/team/auto-cost", contract.ModeQuality, contract.ModeCost},
		{"auto-quality", contract.ModeCost, contract.ModeQuality},
		{"router/auto", contract.ModeBalanced, contract.ModeBalanced},
		{"router/auto", "", contract.ModeQuality},
		{"router/auto-cost-extra", "invalid", contract.ModeQuality},
	} {
		if got := c.ModeForRequest(tc.requested, tc.mode); got != tc.want {
			t.Errorf("ModeForRequest(%q, %q) = %q, want %q", tc.requested, tc.mode, got, tc.want)
		}
	}
}
