package policy

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/contract/fixture"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestRouteFixtures(t *testing.T) {
	root, err := fixture.Root(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "fixtures", "route", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no route fixtures")
	}
	for _, path := range paths {
		f, err := fixture.LoadAs[fixture.RouteCase](t.Context(), filepath.Join("route", filepath.Base(path)))
		if err != nil {
			t.Fatal(err)
		}
		e := f.Expect.Reply
		if e == nil || e.Decision == nil || f.Given.ReplyStub != nil && *f.Given.ReplyStub {
			continue
		}
		want := e.Decision
		if f.Given.State == nil && slices.ContainsFunc(want.Patch, func(op contract.Patch) bool {
			return op.Op == contract.PatchRemove && op.Path == contract.PathThinking
		}) {
			// Flow handles the opening recovery without calling either policy.
			continue
		}
		if slices.Contains([]contract.Reason{contract.ReasonConflictReused, contract.ReasonShadow, contract.ReasonLineageReset}, want.Reason) {
			continue
		}
		t.Run(f.Name, func(t *testing.T) {
			t.Parallel()
			var raw []byte
			var err error
			if f.Given.Catalog.Path != nil {
				raw, err = os.ReadFile(filepath.Join(filepath.Dir(path), *f.Given.Catalog.Path))
			} else {
				raw, err = json.Marshal(f.Given.Catalog.Value)
			}
			if err != nil {
				t.Fatal(err)
			}
			c, err := catalog.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			view, err := protocol.View(f.Expect.Projection.Request)
			if err != nil {
				t.Fatal(err)
			}
			in := Input{Catalog: c, Scope: value(f.Given.State), View: view, Turn: turn.Classify(view, c.Turn().HarnessPrefixes), Advice: f.Given.Classifier.Rating, RequestedModel: f.Input.RequestedModel, AllowedModels: f.Input.AllowedModels, Now: time.UnixMilli(1700000000000)}
			if f.Given.NowMS != nil {
				in.Now = time.UnixMilli(*f.Given.NowMS)
			}
			if in.Scope.N == nil {
				in.Scope.N = new(uint64(1))
			} else {
				in.Scope.N = new(*in.Scope.N + 1)
			}
			// Supply begin's decision point; scheduling and lease ownership are
			// flow/state behavior, not inferred from the expected reply.
			switch f.Name {
			case "no-scope":
				in.Point = contract.ReasonNoScope
			case "review", "review-deferred", "review-no-eligible-pin":
				in.Point = contract.ReasonReview
			case "lease-busy":
				in.Point = contract.ReasonLeaseBusy
			case "late-rating":
				in.Point = contract.ReasonLateRating
			case "escalation", "escalation-activity-recovery", "escalation-shared-adjacent", "escalation-unconsumed":
				in.Point = contract.ReasonEscalation
			}
			if f.Name == "spawn" || f.Name == "spawn-string" {
				in.Turn = turn.NewAsk
			}
			if fail, ok := turn.RepeatedFailure(view); ok {
				in.Failure = &fail
			}
			if data := f.Given.Holds; len(data) > 0 {
				var h struct{ Model, Account []string }
				if err := json.Unmarshal(data, &h); err != nil {
					t.Fatal(err)
				}
				in.HeldModels, in.HeldAccounts = map[string]time.Time{}, map[string]time.Time{}
				for _, m := range h.Model {
					in.HeldModels[m] = in.Now.Add(time.Minute)
				}
				for _, a := range h.Account {
					in.HeldAccounts[a] = in.Now.Add(time.Minute)
				}
			}
			if m := f.Given.MoveCost; m != nil {
				if m.InputTokens > math.MaxInt {
					t.Fatal("move-cost input tokens exceed int range")
				}
				in.InputTokens = new(int(m.InputTokens)) // #nosec G115 -- The preceding MaxInt guard fails the test before this conversion.
				if m.DeniedPair {
					in.DeniedPairs = []ProviderPair{{"mock-a", "mock-b"}}
				}
				in.Cost = func(CostInput) CostEstimate {
					return CostEstimate{Known: true, Stay: Arm{Known: true, HorizonUSD: m.Stay, FirstUSD: m.FirstStay}, Move: Arm{Known: true, HorizonUSD: m.Move, FirstUSD: m.FirstMove}}
				}
			}
			run := ChooseRoute
			if in.Turn == turn.Continuation && in.Point == "" {
				run = ContinueRoute
			}
			d, err := run(in)
			if err != nil {
				t.Fatal(err)
			}
			if string(value(d.Selected).Model) != value(want.Model) || d.Reason != want.Reason {
				t.Fatalf("got %+v / %s (%s), want %q / %s", d.Selected, d.Reason, d.Outcome, value(want.Model), want.Reason)
			}
			for _, op := range want.Patch {
				if op.Path == contract.PathOutputConfigEffort && op.Op == contract.PatchSet {
					var effort contract.Effort
					if err := json.Unmarshal(op.Value, &effort); err != nil {
						t.Fatal(err)
					}
					if d.Selected == nil || d.Selected.Effort != effort {
						t.Fatalf("effort got %+v, want %q", d.Selected, effort)
					}
				}
			}
		})
	}
}
