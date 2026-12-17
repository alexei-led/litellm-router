package state

import (
	"fmt"
	"testing"
	"time"
)

func TestMemorySweepsUntouchedExpiredScopesAndHolds(t *testing.T) {
	now := time.Unix(1700000000, 0)
	m := NewMemory(func() time.Time { return now })
	ctx := t.Context()
	const count = 32
	in := BeginInput{ScopeTTL: time.Second, PendingTTL: time.Second}
	for i := range count {
		in.AttemptID = fmt.Sprintf("018bcfe5-6800-7000-8000-%012d", i)
		if _, err := m.Begin(ctx, [32]byte{byte(i + 1)}, in); err != nil {
			t.Fatal(err)
		}
		if err := m.SetHold(ctx, fmt.Sprint(i), time.Second); err != nil {
			t.Fatal(err)
		}
	}
	liveScope := [32]byte{1}
	liveHold := "0"
	in.AttemptID, in.ScopeTTL = "018bcfe5-6800-7000-8000-000000000099", time.Hour
	if _, err := m.Begin(ctx, liveScope, in); err != nil {
		t.Fatal(err)
	}
	if err := m.SetHold(ctx, liveHold, time.Hour); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Second)
	// SetHold traffic also visits the scope map. No expired key is looked up.
	const unrelated = "unrelated"
	for i := range count {
		before := len(m.records.entries) + len(m.holds.entries)
		if err := m.SetHold(ctx, unrelated, time.Hour); err != nil {
			t.Fatal(err)
		}
		after := len(m.records.entries) + len(m.holds.entries)
		if before-after > 8 {
			t.Fatalf("write %d swept %d entries", i, before-after)
		}
	}
	if scopes, holds := len(m.records.entries), len(m.holds.entries); scopes != 1 || holds != 2 {
		t.Fatalf("retained %d scopes and %d holds; want 1 scope and 2 holds", scopes, holds)
	}
	if _, live, err := m.Read(ctx, liveScope); err != nil || !live {
		t.Fatalf("refreshed scope was swept: live=%t, err=%v", live, err)
	}
	if holds, err := m.Holds(ctx, []string{liveHold, unrelated}); err != nil || holds[liveHold] != time.Hour-time.Second || holds[unrelated] != time.Hour {
		t.Fatalf("refreshed holds were lost: %v, err=%v", holds, err)
	}
}
