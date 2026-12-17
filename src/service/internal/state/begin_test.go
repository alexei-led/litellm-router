package state

import (
	"testing"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

func TestPinnedDomainFallbackPreservesHeldLease(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	lease := contract.Lease{A: "older-ask", Exp: millis(now.Add(time.Second)), OK: new(uint8(1))}
	rec := Record{Lease: new(lease)}
	in := BeginInput{AttemptID: "continuation", Continuation: true}
	// The pinned-to-decide domain fallback calls finishBegin with the old
	// pinned reason and no owned lease. Test that handoff directly: ordinary
	// continuations with a mismatched route rebuild a candidate from run first.
	out, res := finishBegin(rec, BeginResult{Mode: ModeDecide, Reason: contract.ReasonPinned}, in, now)
	if out.Lease == nil || *out.Lease != lease || res.Record.Lease == nil || *res.Record.Lease != lease {
		t.Fatalf("domain fallback changed another attempt's lease: %+v", out.Lease)
	}
}
