package state_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

func TestOutputRecordUpgradeAndRoundTrip(t *testing.T) {
	old, err := state.DecodeRecord([]byte(`{"ver":1}`))
	if err != nil || len(old.Output) != 0 {
		t.Fatalf("old record: %+v, %v", old, err)
	}
	key := contract.OutputIdentity("mock", "model", "high")
	old.Output = map[string]contract.OutputObservation{key: {At: 3, Out: 42}}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	got, err := state.DecodeRecord(raw)
	if err != nil || got.Output[key].Out != 42 {
		t.Fatalf("output round trip: %+v, %v", got.Output, err)
	}
}

func TestPassthroughNoneDoesNotCreateOutputSample(t *testing.T) {
	for _, tc := range []struct {
		name        string
		passthrough bool
		want        bool
	}{{"passthrough", true, false}, {"explicit selection", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			pending := contract.Pending{M: "model", P: "mock", D: "mock", E: "none", PT: tc.passthrough, Seq: 1, Exp: 100}
			in := state.SettleInput{AttemptID: "attempt", Kind: contract.OutcomeSuccess,
				Served: &state.ServedRoute{Model: "model", Provider: "mock", Known: true}, Usage: &contract.Usage{Input: 10, Output: 4}}
			rec, result := state.Settle(state.Record{Pend: map[string]contract.Pending{"attempt": pending}}, in, time.UnixMilli(1))
			_, found := rec.Output[contract.OutputIdentity("mock", "model", "none")]
			if !result.Applied || found != tc.want {
				t.Fatalf("sample found = %t, want %t", found, tc.want)
			}
		})
	}
}

func TestReplayOutputRequiresStagedServingGroup(t *testing.T) {
	for _, model := range []string{"primary", "fallback", "unexpected"} {
		t.Run(model, func(t *testing.T) {
			pending := contract.Pending{M: "primary", P: "anthropic", D: "native", E: "low", Seq: 1, Exp: 100, EffortBeta: true,
				FB: &contract.PendingFallback{M: "fallback", P: "anthropic", E: "low"}}
			in := state.SettleInput{AttemptID: "attempt", Kind: contract.OutcomeSuccess,
				Served: &state.ServedRoute{Model: model, Provider: "anthropic", Known: true}, Usage: &contract.Usage{Input: 10, Output: 4}}
			rec, result := state.Settle(state.Record{Pend: map[string]contract.Pending{"attempt": pending}}, in, time.UnixMilli(1))
			out, found := rec.Output[contract.OutputIdentity("anthropic", model, "low")]
			if !result.Applied || found != (model != "unexpected") || found && out.Out != 4 {
				t.Fatalf("unexpected replay output observations: %+v", rec.Output)
			}
		})
	}
}

func TestOutputObservationsAreBounded(t *testing.T) {
	rec := state.Record{}
	for i, key := range []string{"a", "b", "c", "d", "e"} {
		seq := uint64(i + 1)
		rec.Pend = map[string]contract.Pending{"attempt": {M: key, P: "mock", D: "mock", E: "low", Seq: seq, Exp: 100}}
		in := state.SettleInput{AttemptID: "attempt", Kind: contract.OutcomeSuccess,
			Served: &state.ServedRoute{Model: key, Provider: "mock", Known: true},
			Usage:  &contract.Usage{Input: 10, Output: int64(i)}}
		var result state.SettleResult
		rec, result = state.Settle(rec, in, time.UnixMilli(int64(i+1)))
		if !result.Applied {
			t.Fatalf("attempt %d did not settle", i)
		}
	}
	if len(rec.Output) != 4 || rec.Output[contract.OutputIdentity("mock", "e", "low")].Out != 4 {
		t.Fatalf("unexpected output window: %+v", rec.Output)
	}
	if _, found := rec.Output[contract.OutputIdentity("mock", "a", "low")]; found {
		t.Fatalf("oldest output was not evicted: %+v", rec.Output)
	}
}

func TestOutputObservationRespectsAutoSequence(t *testing.T) {
	p := contract.Pending{M: "model", P: "mock", D: "mock", E: "low", Seq: 2, Exp: 100}
	rec := state.Record{
		Pend:   map[string]contract.Pending{"old": p},
		Auto:   &contract.AutoState{Demand: new(uint8(1)), Obs: new(uint64(3))},
		Output: map[string]contract.OutputObservation{contract.OutputIdentity("mock", "model", "low"): {At: 3, Out: 9}},
	}
	in := state.SettleInput{AttemptID: "old", Kind: contract.OutcomeSuccess,
		Served: &state.ServedRoute{Model: "model", Provider: "mock", Known: true},
		Usage:  &contract.Usage{Input: 10, Output: 4}}
	got, result := state.Settle(rec, in, time.UnixMilli(1))
	key := contract.OutputIdentity("mock", "model", "low")
	if !result.Applied || got.Output[key].Out != 9 {
		t.Fatalf("older Auto success replaced output: %+v", got.Output)
	}
	p.Seq = 4
	got.Pend = map[string]contract.Pending{"new": p}
	in.AttemptID = "new"
	got, result = state.Settle(got, in, time.UnixMilli(5))
	if !result.Applied || got.Output[key].Out != 4 || got.Output[key].At != 5 {
		t.Fatalf("newer Auto success failed to update output: %+v", got.Output)
	}
}

func TestSettleDropsCacheForRemappedProvider(t *testing.T) {
	const original = "mock-a"
	for _, model := range []string{"primary", "fallback"} {
		for _, current := range []string{original, "mock-b"} {
			t.Run(model+"/provider="+current, func(t *testing.T) {
				pending := contract.Pending{M: "primary", P: original, D: "domain-a", E: "medium", Seq: 1, Exp: 2,
					FB: &contract.PendingFallback{M: "fallback", P: original, E: "medium"}}
				key := current + "/" + model + "//medium"
				input := state.SettleInput{AttemptID: "attempt", Kind: contract.OutcomeSuccess,
					OutputFingerprint: new("synthetic-fingerprint"), Usage: &contract.Usage{Input: 20, CacheRead: 10, Output: 4},
					Served: &state.ServedRoute{Model: model, Known: true, Provider: current, Domain: "domain-a", CacheIdentity: key}}
				rec, result := state.Settle(state.Record{Pend: map[string]contract.Pending{"attempt": pending}}, input, time.UnixMilli(1))
				if !result.Applied || rec.Pin == nil || rec.Pin.P != original || len(rec.Prov) != 1 || rec.Prov[0].Provider != original {
					t.Fatalf("settlement lost staged provider: pin=%+v provenance=%+v", rec.Pin, rec.Prov)
				}
				if observed := rec.Output[contract.OutputIdentity(original, model, "medium")]; observed.Out != 4 || len(rec.Output) != 1 {
					t.Fatalf("measured output must use staged provider: %+v", rec.Output)
				}
				if current != original {
					if len(rec.Cache) != 0 {
						t.Fatalf("remap must not warm either provider: %+v", rec.Cache)
					}
				} else if observation, ok := rec.Cache[key]; !ok || observation.Reads != 10 || observation.Out != 4 {
					t.Fatalf("unchanged provider lost measured cache usage: %+v", rec.Cache)
				}
			})
		}
	}
}
