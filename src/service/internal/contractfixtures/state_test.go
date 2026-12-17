package contractfixtures

import (
	"errors"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func checkStateSnapshots(snapshots ...any) error {
	for _, value := range snapshots {
		snapshot, ok := value.(object)
		if !ok {
			continue
		}
		if hasStateMatcher(snapshot) {
			return errors.New("state snapshots must not contain matcher tokens")
		}
		if rate, ok := snapshot["rate"].(object); ok {
			if err := checkRating(rate); err != nil {
				return err
			}
		}
		if pending, ok := snapshot["pend"].(object); ok {
			for _, entry := range pending {
				entry := entry.(object)
				if rate, ok := entry["r"].(object); ok {
					if err := checkRating(rate); err != nil {
						return err
					}
					if vote, ok := entry["v"].(object); ok && (vote["n"] != rate["n"] || vote["k"] != rate["k"]) {
						return errors.New("pending vote n and k must match its rating")
					}
				}
			}
		}
		if vote, ok := snapshot["vote"].(object); ok {
			previous := vote["reset_n"].(float64)
			for i, value := range vote["l"].([]any) {
				tuple := value.([]any)
				sequence, cap := tuple[1].(float64), tuple[2].(float64)
				if sequence <= previous || float64(i+1) > cap {
					return errors.New("vote list must be ordered after reset and already folded to its caps")
				}
				previous = sequence
			}
		}
	}
	return nil
}

func hasStateMatcher(value any) bool {
	switch value := value.(type) {
	case string:
		return matcherToken.MatchString(value)
	case object:
		for key, item := range value {
			if matcherToken.MatchString(key) || hasStateMatcher(item) {
				return true
			}
		}
	case []any:
		for _, item := range value {
			if hasStateMatcher(item) {
				return true
			}
		}
	}
	return false
}

func checkRating(rating object) error {
	var total, correction float64
	probabilities := rating["p"].(object)
	for _, key := range slices.Sorted(maps.Keys(probabilities)) {
		value := probabilities[key].(float64)
		next := total + value
		// Neumaier summation keeps the low-order bits lost in the rounded sum.
		if total >= value {
			correction += (total - next) + value
		} else {
			correction += (value - next) + total
		}
		total = next
	}
	if math.Abs((total+correction)-1) > 1e-12 {
		return errors.New("tier probabilities must sum to one")
	}
	return nil
}

func TestInvalidStateSnapshot(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "api")
	c := schemas(t, root)
	const late = "late-rating"
	const reset = "lineage-reset"
	const conflict = "conflict"
	const pending = "given.commit_conflict.pend.018bcfe5-6800-7000-8000-000000000001"
	const envelope = "fixture envelope"
	const votes = "vote list must be ordered after reset"
	for _, tc := range []struct {
		name, fixture, field string
		value                any
		err                  string
	}{
		{"deferred flag", late, "expect.state_after.rd", float64(2), envelope},
		{"stored due false", late, "given.state.rate.due", false, envelope},
		{"cleared due false", late, "expect.state_after.rate.due", false, envelope},
		{"cleared due null", late, "expect.state_after.rate.due", nil, envelope},
		{"rate clock", late, "given.state.rate.t", "1", envelope},
		{"rate cap", late, "given.state.rate.k", float64(0), envelope},
		{"rate probabilities", late, "given.state.rate.p.low", 0.5, "sum to one"},
		{"classifier probabilities", conflict, "given.classifier.rating.p.high", 0.5, "sum to one"},
		{"pending rate probabilities", conflict, pending + ".r.p.high", 0.5, "sum to one"},
		{"vote clock", late, "given.state.vote.t", "1", envelope},
		{"measured flag", late, "given.state.vote.m", true, envelope},
		{"old vote tuple", late, "given.state.vote.l", []any{[]any{"low", float64(1)}}, envelope},
		{"stale vote", late, "given.state.vote.reset_n", float64(1), votes},
		{"out of order vote", late, "given.state.vote.l", []any{[]any{"low", float64(2), float64(2)}, []any{"low", float64(1), float64(2)}}, votes},
		{"unfolded vote", late, "given.state.vote.l", []any{[]any{"low", float64(1), float64(2)}, []any{"low", float64(2), float64(1)}}, votes},
		{"failure index", reset, "given.state.fail.idx", "4", envelope},
		{"failure marker", reset, "given.state.fail.seen", []any{"b2"}, envelope},
		{"invalid fallback tier", conflict, pending + ".fb.tier", "uncertain", envelope},
		{"missing fallback tier", conflict, pending + ".fb", object{"m": "route-peak", "e": "high"}, envelope},
		{"negative output tokens", "cross-provider-new-ask", "given.state.cache.mock-a/route-small/mock-a-deployment/low.out", float64(-1), envelope},
		{"invalid settled tier", late, "given.state.pin.tier", "uncertain", envelope},
		{"invalid pending tier", conflict, pending + ".tier", "uncertain", envelope},
		{"pending count", conflict, pending + ".c", nil, envelope},
		{"vote add cap", conflict, pending + ".v", object{"n": float64(3), "add": "high"}, envelope},
		{"matcher in initial state", late, "given.state.pin.m", "<any>", "must not contain matcher"},
		{"matcher in conflict state", conflict, pending + ".e", "<unknown>", "must not contain matcher"},
		{"matcher in output state", late, "expect.state_after.vote.route", []any{"route-small", "<any>"}, "must not contain matcher"},
		{"matcher as state key", late, "given.state.cache", object{"<any>": object{"at": float64(0), "reads": float64(0), "in": float64(0), "out": float64(0)}}, "must not contain matcher"},
		{"vote sequence differs from rate", conflict, pending + ".v.n", float64(2), "pending vote n and k"},
		{"vote cap differs from rate", conflict, pending + ".v.k", float64(1), "pending vote n and k"},
		{"invalid pending key", late, "expect.state_after.pend", object{"018bcfe5-6800-4000-8000-000000000002": object{"m": "route-small", "e": "low", "d": "mock-a", "seq": float64(4), "exp": float64(1700000600000), "c": float64(3), "tier": "low"}}, envelope},
		{"invalid lease attempt id", "lease-busy", "given.state.lease.a", "018bcfe5-6800-4000-8000-000000000001", envelope},
		{"incomplete proposal", "auto-snapshot", "pin.proposal", object{"n": float64(8)}, envelope},
		{"invalid proposal fence", "auto-snapshot", "pin.proposal.ce", -1, envelope},
		{"shadow and recovery", "auto-snapshot", "pend.018bcfe5-6800-7000-8000-000000000006.auto_shadow", true, envelope},
		{"false recovery", "auto-snapshot", "pend.018bcfe5-6800-7000-8000-000000000006.auto_recovery", false, envelope},
		{"false shadow", "auto-snapshot", "pend.018bcfe5-6800-7000-8000-000000000007.auto_shadow", false, envelope},
		{"invalid review observation", "auto-snapshot", "rate.obs", "5", envelope},
		{"invalid stored phase", "auto-snapshot", "rate.phase.choice", "other", envelope},
		{"fractional raw demand", "auto-snapshot", "auto.demand", 1.5, envelope},
		{"effective demand not a half step", "auto-snapshot", "auto.routedDemand", 1.25, envelope},
		{"uncertain active phase", "auto-snapshot", "auto.horizon.active", "uncertain", envelope},
		{"active without requests", "auto-snapshot", "auto.horizon.count", float64(0), envelope},
		{"empty completed sample", "auto-snapshot", "auto.horizon.samples.produce", []any{}, envelope},
		{"too many completed samples", "auto-snapshot", "auto.horizon.samples.produce", []any{1, 2, 3, 4, 5, 6}, envelope},
		{"zero completed count", "auto-snapshot", "auto.horizon.samples.produce", []any{0}, envelope},
		{"invalid retained Auto mode", "auto-snapshot", "auto.mode", "unknown", envelope},
		{"reset-only Auto", "auto-snapshot", "auto", object{"act": "code"}, ""},
		{"temporary pending tag", "auto-snapshot", "pend.018bcfe5-6800-7000-8000-000000000001.a", object{"tmp": float64(8)}, ""},
		{"temporary pending tag with acceptance", "auto-snapshot", "pend.018bcfe5-6800-7000-8000-000000000001.a", object{"tmp": float64(8), "accept": 1.5}, envelope},
		{"incomplete pending demand update", "auto-snapshot", "pend.018bcfe5-6800-7000-8000-000000000001.a", object{"demand": float64(2)}, envelope},
		{"review rating missing observation", "auto-snapshot", "rate.obs", nil, envelope},
		{"ask rating has review observation", "auto-snapshot", "rate.t", float64(2), envelope},
		{"pending demand with escalation cause", "auto-snapshot", "pend.018bcfe5-6800-7000-8000-000000000001.a.demandCause", "escalation", envelope},
		{"pending demand with headroom", "auto-snapshot", "pend.018bcfe5-6800-7000-8000-000000000001.a.headroom", true, envelope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind := "route"
			path := filepath.Join(root, "fixtures", kind, tc.fixture+".json")
			if tc.fixture == "auto-snapshot" {
				kind = tc.fixture
				path = filepath.Join(root, "fixtures", tc.fixture+".json")
			}
			fixture := decode(t, read(t, path)).(object)
			fields := strings.Split(tc.field, ".")
			target := fixture
			for _, field := range fields[:len(fields)-1] {
				target = target[field].(object)
			}
			target[fields[len(fields)-1]] = tc.value
			err := checkCase(c, kind, path, fixture)
			if tc.err == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("expected %q, got %v", tc.err, err)
			}
		})
	}
}

// A retry uses the winner's already-resolved fallback tier, not the retry rating.
func TestConflictCopiesResolvedTiers(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "api", "fixtures", "route", "conflict.json")
	data := decode(t, read(t, path)).(object)
	given, want := data["given"].(object), data["expect"].(object)
	catalog := given["catalog"].(object)
	winner := given["commit_conflict"].(object)["pend"].(object)["018bcfe5-6800-7000-8000-000000000001"].(object)
	retry := want["state_after"].(object)["pend"].(object)["018bcfe5-6800-7000-8000-000000000002"].(object)
	activity := winner["r"].(object)["act"]
	fallback := winner["fb"].(object)
	pair := object{"model": fallback["m"], "effort": fallback["e"]}
	if tier := settledActivityTier(catalog, pair, winner["tier"], activity); fallback["tier"] != tier || tier == nil {
		t.Fatalf("winning fallback tier does not match its activity table: got %v, want %v", fallback["tier"], tier)
	}
	for _, key := range []string{"m", "e", "tier", "fb"} {
		if !match(winner[key], retry[key]) {
			t.Errorf("retry did not copy winner's %s", key)
		}
	}
}
