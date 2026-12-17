package policy

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

type parityDecision struct {
	Tier    contract.Tier        `json:"tier"`
	Model   contract.CatalogName `json:"model"`
	Effort  contract.Effort      `json:"effort"`
	Outcome string               `json:"outcome"`
	Reason  contract.Reason      `json:"reason"`
}
type legacyEstimate struct {
	TaxUSD, Threshold, ColdUSD *float64
}
type parityVector struct {
	Name, Fn, Config string
	Input            Input
	Expected         struct {
		parityDecision
		Estimate   json.RawMessage
		Comparison json.RawMessage
	}
	CostInputs struct {
		ByTier map[contract.Tier]CostEstimate
	}
	Golden json.RawMessage
}
type divergence struct {
	Name        string `json:"name"`
	Ref         string `json:"ref"`
	Old, New    parityDecision
	OldEstimate json.RawMessage
	Comparison  json.RawMessage
	NewEstimate *Estimate
}

// Historical synthetic parity vectors predate the separate output map.
// A shared-cache entry does not establish which effort produced its output.
func migrateParityOutputs(in *Input) {
	in.Scope.Output = make(map[string]contract.OutputObservation)
	for _, alias := range in.Catalog.CandidateOrder() {
		m, _ := in.Catalog.Model(alias)
		cache := in.Catalog.CacheFor(alias)
		if cache.EffortScope == "shared" {
			continue
		}
		for effort := range m.Efforts {
			key := CacheIdentity(m, in.Deployments[alias], effort, cache)
			if sample, ok := in.Scope.Cache[key]; ok {
				in.Scope.Output[OutputIdentity(m, effort)] = contract.OutputObservation{At: sample.At, Out: sample.Out}
			}
		}
	}
}

func TestParity(t *testing.T) {
	t.Run("table", testTableParity)
	t.Run("auto", testAutoParity)
}

func testTableParity(t *testing.T) {
	var data struct {
		Catalogs   map[string]json.RawMessage
		Vectors    []parityVector
		Exclusions []struct{ Name, Why, Ref string }
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "parity", "table.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if n := len(data.Vectors) + len(data.Exclusions); n != 875 {
		t.Fatalf("accounted for %d of 875", n)
	}
	t.Logf("%d/875 vectors (%.1f%%), %d excluded", len(data.Vectors), float64(len(data.Vectors))*100/875, len(data.Exclusions))
	seen := map[string]bool{}
	for _, e := range data.Exclusions {
		if e.Name == "" || e.Why == "" || e.Ref == "" || seen[e.Name] {
			t.Fatalf("invalid exclusion: %+v", e)
		}
		seen[e.Name] = true
	}
	catalogs := map[string]*catalog.Catalog{}
	for k, raw := range data.Catalogs {
		c, err := catalog.Parse(raw)
		if err != nil {
			t.Fatalf("catalog %s: %v", k, err)
		}
		catalogs[k] = c
	}
	divergences := []divergence{}
	for _, v := range data.Vectors {
		if v.Name == "" || seen[v.Name] {
			t.Fatalf("duplicate or missing case %q", v.Name)
		}
		seen[v.Name] = true
		t.Run(v.Name, func(t *testing.T) {
			in := v.Input
			in.Catalog = catalogs[v.Config]
			migrateParityOutputs(&in)
			// The historical vectors predate persisted provider identity.
			if in.Scope.Pin != nil {
				pin := *in.Scope.Pin
				if alias, ok := in.Catalog.AliasForGroup(contract.CatalogName(pin.M)); ok {
					m, _ := in.Catalog.Model(alias)
					pin.P, pin.Own = string(m.Provider), new(m.RequiresOwnHistory)
					in.Scope.Pin = &pin
				}
			}
			run := ChooseRoute
			if v.Fn == "continueRoute" {
				run = ContinueRoute
			}
			in.Cost = func(c CostInput) CostEstimate {
				costs, ok := v.CostInputs.ByTier[c.Move.Tier]
				if !ok && v.Fn != "continueRoute" && stringsAfterPin(in.RequestedModel) == "" {
					t.Fatalf("missing legacy cost for tier %q", c.Move.Tier)
				}
				// Native pins and retry reselections did not price these arms.
				// Keep absent legacy cost evidence unknown.
				return costs
			}
			d, err := run(in)
			if err != nil {
				t.Fatal(err)
			}
			old := v.Expected.parityDecision
			if got := parityResult(d); got != old {
				t.Fatalf("old-cost got %+v want %+v", got, old)
			}
			var e legacyEstimate
			if err := json.Unmarshal(v.Expected.Estimate, &e); err != nil {
				t.Fatal(err)
			}
			for _, f := range []struct {
				name string
				want *float64
				get  func(*Estimate) float64
			}{
				{"tax", e.TaxUSD, func(e *Estimate) float64 { return e.TaxUSD }},
				{"threshold", e.Threshold, func(e *Estimate) float64 { return e.Threshold }},
				{"cold write", e.ColdUSD, func(e *Estimate) float64 { return e.Cost.Move.ColdWriteUSD }},
			} {
				if f.want != nil && (d.Estimate == nil || math.Abs(f.get(d.Estimate)-*f.want) > 1e-9) {
					t.Errorf("%s: got %+v want %g", f.name, d.Estimate, *f.want)
				}
			}
			if t.Failed() {
				return
			}
			in.Cost = nil
			gateway, err := run(in)
			if err != nil {
				t.Fatal(err)
			}
			if next := parityResult(gateway); next != old {
				divergences = append(divergences, divergence{v.Name, "contract.md §10 Cross-provider moves", old, next, v.Expected.Estimate, v.Expected.Comparison, gateway.Estimate})
			}
		})
	}
	if t.Failed() {
		return
	}
	path := filepath.Join("testdata", "parity", "cost-model-divergence.json")
	actual, err := json.MarshalIndent(divergences, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	actual = append(actual, '\n')
	if os.Getenv("UPDATE_POLICY_COST_DIVERGENCE") == "1" {
		if err := os.WriteFile(path, actual, 0644); err != nil { // #nosec G306 -- Generated parity vectors are public test fixtures.
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path) // #nosec G304 -- The test harness supplies this fixture path.
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, want) {
		t.Fatalf("%s differs (%d gateway divergences); inspect and regenerate with UPDATE_POLICY_COST_DIVERGENCE=1", path, len(divergences))
	}
	t.Logf("%d gateway cost divergences", len(divergences))
}
func parityResult(d Decision) parityDecision {
	s := value(d.Selected)
	return parityDecision{s.Tier, s.Model, s.Effort, d.Outcome, d.Reason}
}
