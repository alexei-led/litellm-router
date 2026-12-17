package records

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultQueueSize  = 256
	defaultBatchSize  = 32
	defaultFlushEvery = time.Second
)

// WriterOptions bounds the queue and batch. Nonpositive values use defaults
// of 256 records, 32 records and one second. Ticks, when supplied, replaces
// the interval ticker; the caller owns that channel.
type WriterOptions struct {
	QueueSize  int
	BatchSize  int
	FlushEvery time.Duration
	Ticks      <-chan time.Time
}

type Stats struct {
	Enqueued, Written, Dropped, SinkErrors uint64
}

// Writer owns one background goroutine. Use NewWriter, then Close it at shutdown.
type Writer struct {
	mu     sync.RWMutex // Only Close takes the write lock; never held across a sink call.
	closed bool
	queue  chan Record
	done   chan struct{}
	cancel context.CancelFunc

	enqueued   atomic.Uint64
	written    atomic.Uint64
	dropped    atomic.Uint64
	sinkErrors atomic.Uint64
}

// NewWriter starts the worker immediately. A failed sink batch is counted and
// discarded, without retries. A nil sink cannot write and counts as a failure.
func NewWriter(sink Sink, opts WriterOptions) *Writer {
	if opts.QueueSize <= 0 {
		opts.QueueSize = defaultQueueSize
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = defaultBatchSize
	}
	if opts.FlushEvery <= 0 {
		opts.FlushEvery = defaultFlushEvery
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &Writer{queue: make(chan Record, opts.QueueSize), done: make(chan struct{}), cancel: cancel}
	go w.run(ctx, sink, opts)
	return w
}

// Enqueue never waits. It counts an invalid record, a full queue or a writer
// shutting down as a drop and returns false.
func (w *Writer) Enqueue(r Record) bool {
	if r.valid() && w.mu.TryRLock() {
		defer w.mu.RUnlock()
		if !w.closed {
			select {
			case w.queue <- r:
				w.enqueued.Add(1)
				return true
			default:
			}
		}
	}
	w.dropped.Add(1)
	return false
}

// Stats returns a snapshot of the counters. If a sink returns an error, the
// whole failed batch counts as dropped even if the sink wrote part of it.
func (w *Writer) Stats() Stats {
	return Stats{w.enqueued.Load(), w.written.Load(), w.dropped.Load(), w.sinkErrors.Load()}
}

// Close stops intake and waits for queued records to flush. If ctx expires,
// it cancels the sink and discards the remaining queue. The worker can only
// exit once the sink returns. Close can be called more than once.
func (w *Writer) Close(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.queue)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
		return nil
	default:
	}
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		w.cancel()
		return ctx.Err()
	}
}

func (w *Writer) run(ctx context.Context, sink Sink, opts WriterOptions) {
	defer close(w.done)
	defer w.cancel()
	ticks := opts.Ticks
	if ticks == nil {
		ticker := time.NewTicker(opts.FlushEvery)
		defer ticker.Stop()
		ticks = ticker.C
	}
	batch := make([]Record, 0, opts.BatchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		n := uint64(len(batch))
		switch {
		case ctx.Err() != nil:
			w.dropped.Add(n)
		case sink == nil || sink.Write(ctx, batch) != nil:
			w.sinkErrors.Add(1)
			w.dropped.Add(n)
		default:
			w.written.Add(n)
		}
		clear(batch)
		batch = batch[:0]
	}
	for {
		if ctx.Err() != nil {
			// Only Close cancels the worker, after closing the queue.
			w.dropped.Add(uint64(len(batch) + len(w.queue)))
			for range w.queue {
			}
			return
		}
		select {
		case <-ctx.Done():
			continue
		case r, ok := <-w.queue:
			if !ok {
				flush()
				return
			}
			batch = append(batch, r)
			if len(batch) == opts.BatchSize {
				flush()
			}
		case _, ok := <-ticks:
			if !ok {
				ticks = nil
				continue
			}
			flush()
		}
	}
}
