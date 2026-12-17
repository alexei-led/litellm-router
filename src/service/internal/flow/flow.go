// Package flow coordinates routing decisions and authenticated event handling.
package flow

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
)

var (
	ErrInvalidRequest = fmt.Errorf("route: %w", contract.ErrInvalidRequest)
	ErrBadSignature   = fmt.Errorf("event: %w", receipt.ErrBadSignature)
	ErrUnavailable    = fmt.Errorf("flow: %w", state.ErrUnavailable)
)

type Catalogs interface {
	Get(tenant string) (*catalog.Catalog, bool)
}

// Raters supplies the active client for a tenant's catalog snapshot. Clients
// should be reused for unchanged configurations so their breakers persist.
type Raters interface {
	Client(tenant string, config catalog.ClientConfig) rating.Client
}

// recordQueue accepts a record without blocking. The writer owns drop counts,
// draining, and sink I/O.
type recordQueue interface {
	Enqueue(records.Record) bool
}

type receiptCodec interface {
	Sign(receipt.Claims) (string, error)
	Verify(string) (receipt.Claims, error)
}

type Deps struct {
	Catalogs    Catalogs
	Store       state.Store
	Raters      Raters
	Records     recordQueue
	Receipt     receiptCodec
	Now         func() time.Time
	Timing      func(kind, attemptID string, at time.Time)
	NewID       func() (string, error)
	Cost        policy.CostFunc
	DeniedPairs []policy.ProviderPair
}

type Options struct {
	Budget       time.Duration
	StoreTimeout time.Duration
	BoundedWait  time.Duration
}

type Flow struct {
	deps                                                                                        Deps
	opts                                                                                        Options
	mu                                                                                          sync.Mutex
	closed                                                                                      chan struct{}
	secondary                                                                                   sync.Map // secondary cause string to *atomic.Uint64
	work                                                                                        sync.WaitGroup
	statelessStoreErrors, recordErrors, lateRateErrors, eventDuplicates, eventLost, costUnknown atomic.Uint64

	eventAttributionUnknown, lateReplyStaged atomic.Uint64
}

func New(deps Deps, opts Options) *Flow {
	if opts.Budget <= 0 {
		opts.Budget = 400 * time.Millisecond
	}
	if opts.StoreTimeout <= 0 {
		opts.StoreTimeout = 25 * time.Millisecond
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.NewID == nil {
		deps.NewID = func() (string, error) { return uuid7(deps.Now()) }
	}
	deps.DeniedPairs = slices.Clone(deps.DeniedPairs)
	return &Flow{deps: deps, opts: opts}
}

func (f *Flow) Counters() map[string]uint64 {
	out := map[string]uint64{
		"stateless_store_error":     f.statelessStoreErrors.Load(),
		"record_error":              f.recordErrors.Load(),
		"late_rate_error":           f.lateRateErrors.Load(),
		"event_duplicate":           f.eventDuplicates.Load(),
		"event_lost":                f.eventLost.Load(),
		"event_attribution_unknown": f.eventAttributionUnknown.Load(),
		"late_reply_staged":         f.lateReplyStaged.Load(),
		"cost_unknown":              f.costUnknown.Load(),
	}
	f.secondary.Range(func(key, v any) bool {
		out["secondary_"+key.(string)] = v.(*atomic.Uint64).Load()
		return true
	})
	return out
}

// Close stops admitting classifier jobs and waits for admitted jobs. The
// records writer is owned by the caller and can be drained after Close.
func (f *Flow) Close(ctx context.Context) error {
	f.mu.Lock()
	if f.closed == nil {
		f.closed = make(chan struct{})
		go func() { f.work.Wait(); close(f.closed) }()
	}
	done := f.closed
	f.mu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func uuid7(now time.Time) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	ms := uint64(now.UnixMilli())
	// UUIDv7 stores the low 48 bits of the millisecond timestamp.
	var timestamp [8]byte
	binary.BigEndian.PutUint64(timestamp[:], ms)
	copy(b[:6], timestamp[2:])
	b[6] = 0x70 | b[6]&0xf
	b[8] = 0x80 | b[8]&0x3f
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func value[T any](p *T) T {
	if p != nil {
		return *p
	}
	var v T
	return v
}

func (f *Flow) storeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, f.opts.StoreTimeout)
}

func unavailable(err error) error { return fmt.Errorf("%w: %w", ErrUnavailable, err) }

func (f *Flow) enqueue(record records.Record, err error) {
	if err != nil {
		f.recordErrors.Add(1)
		return
	}
	if f.deps.Records != nil {
		f.deps.Records.Enqueue(record)
	}
}
