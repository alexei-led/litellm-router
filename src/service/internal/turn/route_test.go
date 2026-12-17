package turn_test

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestRouteFixtures(t *testing.T) {
	const ask, loop = turn.NewAsk, turn.Continuation
	points := map[string]turn.Point{
		"auto-adaptive-return":                  ask,
		"auto-plan-account-hold":                ask,
		"auto-plan-preference":                  ask,
		"apply-fault":                           ask,
		"classifier-unavailable-eligible-pin":   ask,
		"classifier-unavailable-held-pin":       ask,
		"classifier-unavailable-ineligible-pin": ask,
		"classifier-unavailable-keyword":        ask,
		"classifier-unavailable":                ask,
		"classifier-timeout-after-state-loss":   ask,
		"conflict":                              ask,
		"configured-alias":                      ask,
		"continuation":                          loop,
		"cost-unknown":                          ask,
		"denied-pair-new-ask":                   ask,
		"denied-pair-after-state-loss":          ask,
		"provider-move-after-state-loss":        ask,
		"recovered-continuation":                loop,
		"recovered-continuation-auto":           loop,
		"cross-provider-new-ask":                ask,
		"escalation-activity-recovery":          loop,
		"escalation-shared-adjacent":            loop,
		"escalation-unconsumed-new-ask":         ask,
		"escalation-unconsumed":                 loop,
		"escalation":                            loop,
		"gate-rejected":                         ask,
		"guard-1":                               ask, "guard-2": ask, "guard-3": ask, "guard-4": ask,
		"guard-5": ask, "guard-6": ask, "guard-7": ask,
		"hold-account-exhausted":   ask,
		"hold-ordered":             ask,
		"hold-reselection":         ask,
		"hold":                     ask,
		"empty-team-no-fallback":   "",
		"invalid-team-no-fallback": "",
		"keyword-punctuation":      ask,
		"keyword":                  ask,
		"late-rating":              loop,
		"lease-busy":               ask,
		"lineage-reset":            ask,
		"new-ask":                  ask,
		"no-team-default-group":    ask,
		"no-team-no-group":         ask,
		"no-scope":                 ask,
		"non-messages":             "", "non-router-model": "",
		"pin-model":              ask,
		"recovered-alias-repair": loop,
		"retry":                  loop,
		"review-deferred":        loop,
		"review-no-eligible-pin": loop,
		"review":                 loop,
		"route-bad_signature":    ask, "route-contract_version": ask,
		"route-invalid_request": ask, "route-too_large": ask, "route-unavailable": ask,
		"shadow":                              ask,
		"spawn-string":                        ask,
		"spawn":                               ask,
		"trailing-system-auto":                ask,
		"trailing-system-keyword":             ask,
		"trailing-system-new-ask":             ask,
		"trailing-system-spawn":               ask,
		"stream-options-absent":               ask,
		"stream-options-explicit":             ask,
		"stream-options-fallback":             ask,
		"stream-options-injected":             ask,
		"stream-options-supported":            ask,
		"unknown-provenance":                  ask,
		"unconfigured-alias":                  "",
		"vision-auto-cold-cap":                ask,
		"vision-auto-cold-cost":               ask,
		"vision-auto-cross-provider-pin":      ask,
		"vision-auto-explicit-zero":           ask,
		"vision-auto-pin-missing-context":     ask,
		"vision-auto-tier-capability":         ask,
		"vision-table-balanced-alias":         ask,
		"vision-table-cold-cap":               ask,
		"vision-table-cold-cost":              ask,
		"vision-table-phase-accepted":         ask,
		"vision-table-phase-rejected":         ask,
		"vision-table-quality-cap":            ask,
		"vision-table-quality-configured-max": ask,
		"vision-table-quality-step":           ask,
	}
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "fixtures", "route", "*.json"))
	if err != nil || len(paths) != len(points) {
		t.Fatalf("got %d fixtures for %d golden rows: %v", len(paths), len(points), err)
	}
	prefixes := fixturePrefixes(t)
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want, ok := points[name]
			if !ok {
				t.Fatal("missing point expectation")
			}
			f := loadFixture[fixture.RouteCase](t, "route/"+filepath.Base(path))
			p := f.Expect.Projection
			if p == nil {
				if want != "" {
					t.Fatal("missing projection")
				}
				return
			}
			v := viewOf(t, p.Request)
			if got := turn.Classify(v, prefixes); got != want {
				t.Errorf("point = %q, want %q", got, want)
			}
			spawn := name == "spawn" || name == "spawn-string" || name == "trailing-system-spawn"
			if got := turn.IsSpawn(p.Identity.Child, f.Given.State != nil); got != spawn {
				t.Errorf("spawn = %v, want %v", got, spawn)
			}
			if spawn {
				prompt, ok := turn.SpawnAsk(v, prefixes)
				if want := f.Expect.ClassifierPrompt.Value; !ok || want == nil || prompt != *want {
					t.Errorf("spawn text = %q, %v, does not match fixture", prompt, ok)
				}
			}
			if name == "review" || name == "review-deferred" || name == "review-no-eligible-pin" {
				s := f.Given.State
				if !turn.ReviewDue(*s.N+1, 4, *s.RD == 1) {
					t.Error("review is not due")
				}
			}
			if strings.HasPrefix(name, "escalation") {
				got, ok := turn.RepeatedFailure(v)
				if want := (turn.Failure{Signature: f.Given.State.Fail.Sig, Index: 6}); !ok || got != want {
					t.Errorf("repeat = %+v, %v, want %+v", got, ok, want)
				}
			}
			checkFixtureLineage(t, v, f)
		})
	}
}

func checkFixtureLineage(t *testing.T, v protocol.TurnView, f fixture.RouteCase) {
	t.Helper()
	for _, snapshot := range []struct {
		path  string
		state *contract.ScopeSnapshot
	}{
		{"given.state", f.Given.State},
		{"given.commit_conflict", f.Given.CommitConflict},
		{"expect.state_after", f.Expect.StateAfter},
	} {
		if snapshot.state == nil || snapshot.state.Lin == nil {
			continue
		}
		lin := snapshot.state.Lin
		if lin.C == uint64(len(v.Messages))+1 {
			// The last message is excluded, so this snapshot's prefix is
			// available even though the full request is shorter than C.
			_, hash := turn.Lineage(protocol.TurnView{Messages: append(append([]protocol.Message(nil), v.Messages...), protocol.Message{})})
			if hash != lin.H {
				t.Errorf("%s.lin: got %s, want %s", snapshot.path, hash, lin.H)
			}
			continue
		}
		count := lin.C
		if count > math.MaxInt {
			t.Fatalf("%s.lin: fixture count exceeds int range", snapshot.path)
		}
		hash, ok := turn.PrefixHash(v, int(count)) // #nosec G115 -- The preceding MaxInt guard fails the test before this conversion.
		if f.Name == "lineage-reset" && snapshot.path == "given.state" {
			if ok && hash == lin.H {
				t.Error("pre-reset lineage matches the shorter incoming history")
			}
		} else if !ok || hash != lin.H {
			t.Errorf("%s.lin: count %d, got %q (%v), want %q", snapshot.path, lin.C, hash, ok, lin.H)
		}
	}
}

func fixturePrefixes(t *testing.T) []string {
	t.Helper()
	c := loadFixture[contract.Catalog](t, "catalog.json")
	var cfg struct{ HarnessPrefixes []string }
	if err := json.Unmarshal(c.Turn, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.HarnessPrefixes
}

func loadFixture[T any](t *testing.T, path string) T {
	t.Helper()
	v, err := fixture.LoadAs[T](t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func viewOf(t *testing.T, p contract.Projection) protocol.TurnView {
	t.Helper()
	v, err := protocol.View(p)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
