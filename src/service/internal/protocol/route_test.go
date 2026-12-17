package protocol_test

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

type fixtureCatalog map[string]map[string]json.RawMessage

func (c fixtureCatalog) EffortsOf(alias string) (map[string]json.RawMessage, bool) {
	efforts, ok := c[alias]
	return efforts, ok
}

func TestRouteFixtures(t *testing.T) {
	const (
		ask      = "0:user/text"
		thinking = ask + " 1:assistant/thinking/text 2:user/text"
		loop     = ask + " 1:assistant/tool_use=read 2:user/tool_result"
		repair   = ask + " 1:assistant/thinking/tool_use=read 2:user/tool_result"
		repeated = loop + " 3:assistant/tool_use=code 4:user/tool_result 5:assistant/tool_use=read 6:user/tool_result"
		dialogue = ask + " 1:assistant/text 2:user/text"
		small    = "route-small"
		big      = "route-big"
		other    = "route-other"
	)
	// Model is the catalog alias for the reply's gateway group; the effort
	// comes from the served pair in the indicated route, pin or pending entry
	// (or the sole supported effort of the target in an adapter stub).
	// History arguments come from the fixture reply. A dash in the decision
	// columns (empty string) means nil model or no service decision.
	rows := map[string]struct {
		view, alias, effort, source string
		thinkingOrdinal             []int
		wantErr                     string
	}{
		"auto-adaptive-return":                  {ask, small, "low", "new_ask", nil, ""},
		"auto-plan-account-hold":                {ask, "deepseek-flash", "medium", "hold", nil, ""},
		"auto-plan-preference":                  {ask, "claude-sonnet-5-5", "medium", "new_ask", nil, ""},
		"apply-fault":                           {ask, small, "low", "adapter stub", nil, ""},
		"classifier-unavailable-eligible-pin":   {thinking, big, "high", "eligible pin", []int{1}, ""},
		"classifier-unavailable-held-pin":       {thinking, small, "low", "hold reselection", []int{1}, ""},
		"classifier-unavailable-ineligible-pin": {thinking, "", "", "ineligible pin", []int{1}, ""},
		"classifier-unavailable-keyword":        {thinking, small, "low", "keyword → micro", []int{1}, ""},
		"classifier-unavailable":                {ask, "", "", "no pin", nil, ""},
		"classifier-timeout-after-state-loss":   {thinking, "", "", "unknown history", []int{1}, ""},
		"conflict":                              {thinking, big, "high", "winning pending entry", []int{1}, ""},
		"configured-alias":                      {ask, small, "low", "configured alias", nil, ""},
		"continuation":                          {loop, small, "low", "pin", nil, ""},
		"cost-unknown":                          {ask, small, "low", "retained route", nil, ""},
		"cross-provider-new-ask":                {thinking, other, "medium", "inline low route", []int{1}, ""},
		"denied-pair-new-ask":                   {thinking, small, "low", "denied move", []int{1}, ""},
		"denied-pair-after-state-loss":          {thinking, small, "low", "denied from alias default", []int{1}, ""},
		"provider-move-after-state-loss":        {thinking, other, "medium", "allowed from alias default", []int{1}, ""},
		"recovered-continuation":                {repair, "", "", "opening repair", []int{1}, ""},
		"recovered-continuation-auto":           {repair, "", "", "opening repair", []int{1}, ""},
		"escalation-activity-recovery":          {repeated, "route-peak", "high", "activity column", nil, ""},
		"escalation-shared-adjacent":            {repeated, big, "high", "first distinct pair", nil, ""},
		"escalation-unconsumed-new-ask":         {repeated + " 7:assistant/text 8:user/text", big, "high", "rated high route", nil, ""},
		"escalation-unconsumed":                 {repeated, big, "high", "retained pin", nil, ""},
		"escalation":                            {repeated, big, "high", "next distinct pair", nil, ""},
		"gate-rejected":                         {ask, "", "", "no eligible route", nil, ""},
		"guard-1":                               {ask, "route-unknown", "high", "stub has no catalog alias", nil, "unknown model alias"},
		"guard-2":                               {ask, big, "high", "adapter stub", nil, ""},
		"guard-3":                               {ask, big, "high", "adapter stub", nil, ""},
		"guard-4":                               {ask, big, "high", "adapter stub", nil, ""},
		"guard-5":                               {ask, big, "high", "adapter stub with denied path", nil, "/temperature"},
		"guard-6":                               {ask, big, "high", "adapter stub with user ordinal", nil, "must be an assistant"},
		"guard-7":                               {ask, big, "high", "adapter stub", nil, ""},
		"hold-account-exhausted":                {ask, "", "", "no candidate", nil, ""},
		"hold-ordered":                          {ask, "route-standin", "low", "held pair's stand-in", nil, ""},
		"hold-reselection":                      {ask, big, "high", "stronger unheld tier", nil, ""},
		"hold":                                  {ask, "", "", "no candidate", nil, ""},
		"empty-team-no-fallback":                {},
		"invalid-team-no-fallback":              {},
		"keyword-punctuation":                   {ask, big, "high", "rated high route", nil, ""},
		"keyword":                               {ask, small, "low", "keyword → micro", nil, ""},
		"late-rating":                           {loop, small, "low", "pending pair", nil, ""},
		"lease-busy":                            {thinking + " 3:assistant/text 4:user/text", small, "low", "pin", []int{1}, ""},
		"lineage-reset":                         {ask, small, "low", "rated low route", nil, ""},
		"new-ask":                               {ask, small, "low", "rated low route", nil, ""},
		"no-team-default-group":                 {ask, small, "low", "rated low route", nil, ""},
		"no-team-no-group":                      {ask, small, "low", "retained route", nil, ""},
		"no-scope":                              {ask, small, "low", "rated low route", nil, ""},
		"non-messages":                          {},
		"non-router-model":                      {},
		"pin-model":                             {ask, big, "high", "pinned high route", nil, ""},
		"recovered-alias-repair":                {ask + " 1:assistant/redacted_thinking/text 2:user/text 3:assistant/thinking/tool_use=read 4:user/tool_result", "", "", "adapter recovery stub", []int{1, 3}, ""},
		"retry":                                 {loop, small, "low", "reused pair", nil, ""},
		"review-deferred":                       {loop + " 3:assistant/text 4:user/text", small, "low", "pin", nil, ""},
		"review-no-eligible-pin":                {loop, "", "", "no eligible pin", nil, ""},
		"review":                                {loop, small, "low", "pin", nil, ""},
		"route-bad_signature":                   {view: ask},
		"route-contract_version":                {view: ask},
		"route-invalid_request":                 {view: ask},
		"route-too_large":                       {view: ask},
		"route-unavailable":                     {view: ask},
		"shadow":                                {ask, "", "", "shadow does not apply", nil, ""},
		"spawn-string":                          {dialogue, small, "low", "rated low route", nil, ""},
		"spawn":                                 {dialogue + "/text/text", small, "low", "rated low route", nil, ""},
		"trailing-system-auto":                  {ask + " 1:system/text", "deepseek-flash", "medium", "new_ask", nil, ""},
		"trailing-system-keyword":               {ask + " 1:system/text", small, "low", "keyword → micro", nil, ""},
		"trailing-system-new-ask":               {ask + " 1:system/text", small, "low", "rated low route", nil, ""},
		"trailing-system-spawn":                 {dialogue + "/text/text 3:system/text", small, "low", "rated low route", nil, ""},
		"stream-options-absent":                 {ask, big, "high", "adapter stub", nil, ""},
		"stream-options-explicit":               {ask, big, "high", "adapter stub", nil, ""},
		"stream-options-fallback":               {ask, big, "high", "adapter stub", nil, ""},
		"stream-options-injected":               {ask, big, "high", "adapter stub", nil, ""},
		"stream-options-supported":              {ask, big, "high", "adapter stub", nil, ""},
		"unknown-provenance":                    {thinking, other, "medium", "inline low route", []int{1}, ""},
		"unconfigured-alias":                    {},
		"vision-auto-cold-cap":                  {ask, "", "", "gate_rejected", nil, ""},
		"vision-auto-cold-cost":                 {ask, "deepseek-flash", "medium", "new_ask", nil, ""},
		"vision-auto-cross-provider-pin":        {ask, "deepseek-flash", "medium", "pin_model", nil, ""},
		"vision-auto-explicit-zero":             {ask, "claude-sonnet-5-5", "medium", "new_ask", nil, ""},
		"vision-auto-pin-missing-context":       {ask, "", "", "gate_rejected", nil, ""},
		"vision-auto-tier-capability":           {ask, "glm-5.4", "medium", "new_ask", nil, ""},
		"vision-table-balanced-alias":           {ask, "claude-sonnet-5-5", "medium", "new_ask", nil, ""},
		"vision-table-cold-cap":                 {ask, "", "", "gate_rejected", nil, ""},
		"vision-table-cold-cost":                {ask, "deepseek-flash", "medium", "new_ask", nil, ""},
		"vision-table-phase-accepted":           {ask, "claude-sonnet-5-5", "high", "new_ask", nil, ""},
		"vision-table-phase-rejected":           {ask, "claude-sonnet-5-5", "medium", "new_ask", nil, ""},
		"vision-table-quality-cap":              {ask, "deepseek-flash", "high", "new_ask", nil, ""},
		"vision-table-quality-configured-max":   {ask, "deepseek-flash", "max", "new_ask", nil, ""},
		"vision-table-quality-step":             {ask, "deepseek-flash", "high", "new_ask", nil, ""},
	}
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "fixtures/route/*.json"))
	if err != nil || len(paths) != len(rows) {
		t.Fatalf("got %d fixtures for %d golden rows: %v", len(paths), len(rows), err)
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want, ok := rows[name]
			if !ok {
				t.Fatal("missing golden row")
			}
			f := load[fixture.RouteCase](t, "route/"+filepath.Base(path))
			if f.Expect.Projection == nil {
				if want.view != "" || f.Expect.Reply != nil {
					t.Fatal("unexpected adapter bypass")
				}
				return
			}
			view, err := protocol.View(f.Expect.Projection.Request)
			if err != nil {
				t.Fatal(err)
			}
			if got := summary(view); got != want.view || view.HasImages || !slices.Equal(view.ThinkingOrdinals(), want.thinkingOrdinal) {
				t.Fatalf("view = %s; images = %v; thinking = %v; want %s; no images; thinking = %v", got, view.HasImages, view.ThinkingOrdinals(), want.view, want.thinkingOrdinal)
			}
			if f.Expect.Reply == nil || f.Expect.Reply.Decision == nil {
				if want.source != "" {
					t.Fatal("missing decision reply")
				}
				return
			}
			reply := f.Expect.Reply.Decision
			d := protocol.Decision{Effort: want.effort, ThinkingOff: want.view == repair || name == "recovered-alias-repair"}
			var catalog fixtureCatalog
			if want.alias != "" {
				d.Model = new(want.alias)
				model := f.Given.Catalog.Value.Models[contract.CatalogName(want.alias)]
				if reply.Model == nil || (*reply.Model != string(model.GatewayModel) && name != "guard-1") {
					t.Fatalf("%s: reply model does not match catalog alias %s", want.source, want.alias)
				}
				if model.Efforts != nil {
					efforts := make(map[string]json.RawMessage, len(model.Efforts))
					for level, values := range model.Efforts {
						efforts[string(level)] = values
					}
					catalog = fixtureCatalog{want.alias: efforts}
				}
			} else if reply.Model != nil {
				t.Fatal("expected nil model")
			}
			if name == "guard-5" {
				// This stub adds a remove outside the allowlist. Try the same
				// forbidden path as a catalog set: catalog patches cannot remove keys.
				catalog[want.alias][want.effort] = json.RawMessage(`{"/temperature":null}`)
			}
			for _, op := range reply.History {
				switch op.Op {
				case contract.HistoryStripThinking:
					for _, ordinal := range op.Ordinals {
						if ordinal > math.MaxInt {
							t.Fatal("fixture strip_thinking ordinal exceeds int range")
						}
						d.StripThinking = append(d.StripThinking, int(ordinal)) // #nosec G115 -- The preceding MaxInt guard fails the test before this conversion.
					}
				case contract.HistoryStripKeyword:
					ordinal := *op.Ordinal
					if ordinal > math.MaxInt {
						t.Fatal("fixture strip_keyword ordinal exceeds int range")
					}
					d.StripKeyword = &protocol.KeywordStrip{Ordinal: int(ordinal), Keyword: *op.Keyword} // #nosec G115 -- The preceding MaxInt guard fails the test before this conversion.
				}
			}
			patch, history, err := protocol.Ops(view, d, catalog)
			if want.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), want.wantErr) || patch != nil || history != nil {
					t.Fatalf("Ops = %v, %v, %v; want no ops and %q", patch, history, err, want.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertJSON(t, reply.Patch, patch)
			assertJSON(t, reply.History, history)
		})
	}
}

func load[T any](t *testing.T, path string) T {
	t.Helper()
	v, err := fixture.LoadAs[T](t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func assertJSON(t *testing.T, want, got any) {
	t.Helper()
	marshal := func(v any) json.RawMessage {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if err := fixture.Match(marshal(want), marshal(got)); err != nil {
		t.Fatal(err)
	}
}

func summary(view protocol.TurnView) string {
	var b strings.Builder
	for i, m := range view.Messages {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%d:%s", m.Ordinal, m.Role)
		for _, part := range m.Parts {
			fmt.Fprintf(&b, "/%s", part.Kind)
			if part.Act != "" {
				fmt.Fprintf(&b, "=%s", part.Act)
			}
		}
	}
	return b.String()
}
