package flow

import (
	"context"
	"errors"
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
)

// recordQueueStub records calls synchronously; writer tests cover queueing and drops.
type recordQueueStub struct{ records.Memory }

func (q *recordQueueStub) Enqueue(r records.Record) bool {
	return q.Write(context.Background(), []records.Record{r}) == nil
}

type failingReceiptCodec struct {
	claims receipt.Claims
	err    error
}

func (c failingReceiptCodec) Sign(receipt.Claims) (string, error) { return "", c.err }
func (c failingReceiptCodec) Verify(string) (receipt.Claims, error) {
	return c.claims, c.err
}

func TestReceiptPortErrors(t *testing.T) {
	d, req, _ := setup(t, "no-scope")
	failed := errors.New("receipt codec failed")
	claims := receipt.Claims{Tenant: req.Identity.Tenant, AttemptID: req.AttemptID, DecisionID: decisionID}
	d.Receipt = failingReceiptCodec{claims: claims, err: failed}
	f := New(d, Options{})
	if _, err := f.Route(t.Context(), req); !errors.Is(err, ErrUnavailable) || !errors.Is(err, failed) {
		t.Errorf("signing failure = %v, want unavailable wrapping the codec error", err)
	}
	outcome := contract.Outcome{Receipt: "fixture", Kind: contract.OutcomeFailure}
	if err := f.Outcome(t.Context(), outcome); !errors.Is(err, ErrBadSignature) {
		t.Errorf("verification failure = %v, want bad signature", err)
	}
	d.Receipt = failingReceiptCodec{claims: claims}
	sink := new(recordQueueStub)
	d.Records = sink
	accepted := New(d, Options{})
	if err := accepted.Outcome(t.Context(), outcome); err != nil {
		t.Fatalf("valid claims without a codec error: %v", err)
	}
	if got := len(sink.Records()); got != 1 || accepted.Counters()["record_error"] != 0 {
		t.Fatalf("wrote %d outcome records, counters = %v", got, accepted.Counters())
	}
}
