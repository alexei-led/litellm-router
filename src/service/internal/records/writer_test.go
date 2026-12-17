package records

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type sinkFunc func(context.Context, []Record) error

func (f sinkFunc) Write(ctx context.Context, batch []Record) error { return f(ctx, batch) }

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type partialWriter struct {
	buf      bytes.Buffer
	firstErr error
}

func (w *partialWriter) Write(p []byte) (int, error) {
	if w.buf.Len() == 0 {
		n, _ := w.buf.Write(p[:len(p)/2])
		return n, w.firstErr
	}
	return w.buf.Write(p)
}

func TestJSONLIsolatesPartialWrite(t *testing.T) {
	for _, tc := range []struct {
		name           string
		firstErr, want error
	}{
		{"I/O error", io.ErrClosedPipe, io.ErrClosedPipe},
		{"short write without error", nil, io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &partialWriter{firstErr: tc.firstErr}
			sink := JSONL(w)
			r := writerRecord(t)
			if err := sink.Write(t.Context(), []Record{r}); !errors.Is(err, tc.want) {
				t.Errorf("partial write: got %v, want %v", err, tc.want)
			}
			if err := sink.Write(t.Context(), []Record{r, r}); err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			lines := bytes.Split(w.buf.Bytes(), []byte{'\n'})
			if len(lines) != 4 || len(lines[0]) == 0 || json.Valid(lines[0]) ||
				!bytes.Equal(lines[1], want) || !bytes.Equal(lines[2], want) || len(lines[3]) != 0 {
				t.Fatalf("expected one isolated fragment followed by two complete lines; got %q", w.buf.Bytes())
			}
		})
	}
}

func writerRecord(t *testing.T) Record {
	t.Helper()
	r, err := NewDecision(testDecision(), testClock)
	return mustRecord(t, r, err)
}

func writerContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func startWriter(t *testing.T, sink Sink, options WriterOptions) *Writer {
	t.Helper()
	w := NewWriter(sink, options)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		_ = w.Close(ctx)
	})
	return w
}

func waitFor[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

func TestWriterDropsWithoutWaitingForSink(t *testing.T) {
	ctx := writerContext(t)
	started := make(chan struct{}, 3)
	release := make(chan struct{})
	w := startWriter(t, sinkFunc(func(ctx context.Context, _ []Record) error {
		started <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}), WriterOptions{QueueSize: 2, BatchSize: 1, Ticks: make(chan time.Time)})
	r := writerRecord(t)
	if !w.Enqueue(r) {
		t.Fatal("first record dropped")
	}
	waitFor(t, ctx, started)
	queued := make(chan [3]bool, 1)
	go func() { queued <- [3]bool{w.Enqueue(r), w.Enqueue(r), w.Enqueue(r)} }()
	if got := waitFor(t, ctx, queued); got != [3]bool{true, true, false} {
		t.Fatalf("enqueue: %v", got)
	}
	close(release)
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, w.done)
	if w.Enqueue(r) {
		t.Fatal("closed writer accepted a record")
	}
	if got := w.Stats(); got != (Stats{Enqueued: 3, Written: 3, Dropped: 2}) {
		t.Fatalf("stats: %+v", got)
	}
}

func TestWriterFlushesFullBatchTickAndClose(t *testing.T) {
	ctx := writerContext(t)
	ticks := make(chan time.Time)
	batches := make(chan int, 4)
	w := startWriter(t, sinkFunc(func(_ context.Context, batch []Record) error {
		batches <- len(batch)
		return nil
	}), WriterOptions{QueueSize: 4, BatchSize: 2, Ticks: ticks})
	r := writerRecord(t)
	for range 2 {
		if !w.Enqueue(r) {
			t.Fatal("full batch dropped")
		}
	}
	if n := waitFor(t, ctx, batches); n != 2 {
		t.Fatalf("size flush wrote %d records", n)
	}
	if !w.Enqueue(r) {
		t.Fatal("record for tick flush dropped")
	}
tickFlush:
	for {
		select {
		case <-ctx.Done():
			t.Fatal("tick did not flush partial batch")
		case ticks <- testClock():
		case n := <-batches:
			if n != 1 {
				t.Fatalf("tick flush wrote %d records", n)
			}
			break tickFlush
		}
	}
	close(ticks)
	if !w.Enqueue(r) {
		t.Fatal("record for Close flush dropped")
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if n := waitFor(t, ctx, batches); n != 1 {
		t.Fatalf("Close flush wrote %d records", n)
	}
	if got := w.Stats(); got != (Stats{Enqueued: 4, Written: 4}) {
		t.Fatalf("stats: %+v", got)
	}
}

func TestWriterCancelledCloseStopsWorker(t *testing.T) {
	ctx := writerContext(t)
	started := make(chan struct{})
	w := startWriter(t, sinkFunc(func(ctx context.Context, _ []Record) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}), WriterOptions{QueueSize: 2, BatchSize: 1})
	r := writerRecord(t)
	if !w.Enqueue(r) {
		t.Fatal("dropped first record")
	}
	waitFor(t, ctx, started)
	if !w.Enqueue(r) {
		t.Fatal("dropped queued record")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := w.Close(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close: %v", err)
	}
	waitFor(t, ctx, w.done)
	if got := w.Stats(); got != (Stats{Enqueued: 2, Dropped: 2, SinkErrors: 1}) {
		t.Fatalf("stats: %+v", got)
	}
	if err := w.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestWriterContinuesAfterSinkError(t *testing.T) {
	ctx := writerContext(t)
	mem := NewMemory()
	calls := 0
	w := startWriter(t, sinkFunc(func(ctx context.Context, batch []Record) error {
		calls++
		if calls == 1 {
			return io.ErrClosedPipe
		}
		return mem.Write(ctx, batch)
	}), WriterOptions{QueueSize: 3, BatchSize: 2, Ticks: make(chan time.Time)})
	r := writerRecord(t)
	if w.Enqueue(Record{}) {
		t.Fatal("accepted invalid record")
	}
	for range 3 {
		if !w.Enqueue(r) {
			t.Fatal("dropped valid record")
		}
	}
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.Stats(); got != (Stats{Enqueued: 3, Written: 1, Dropped: 3, SinkErrors: 1}) {
		t.Fatalf("stats: %+v", got)
	}
	if got := mem.Records(); len(got) != 1 || got[0] != r {
		t.Fatalf("unexpected memory contents: %v", got)
	}
}

func TestWriterConcurrentEnqueueAndClose(t *testing.T) {
	ctx := writerContext(t)
	mem := NewMemory()
	const producers, perProducer = 32, 64
	flushing, release := make(chan struct{}), make(chan struct{}, 1)
	const capacity = 1 + producers*perProducer
	w := startWriter(t, sinkFunc(func(ctx context.Context, batch []Record) error {
		close(flushing)
		select {
		case <-release:
			return mem.Write(ctx, batch)
		case <-ctx.Done():
			return ctx.Err()
		}
	}), WriterOptions{QueueSize: capacity, BatchSize: capacity + 1, Ticks: make(chan time.Time)})
	defer close(release)
	r := writerRecord(t)
	if !w.Enqueue(r) {
		t.Fatal("writer rejected the record before shutdown")
	}
	var wg sync.WaitGroup
	for range producers {
		wg.Go(func() {
			for range perProducer {
				w.Enqueue(r)
			}
		})
	}
	closed := make(chan error, 1)
	go func() { closed <- w.Close(ctx) }()
	// Only Close can flush a batch this small, and the sink holds it open.
	waitFor(t, ctx, flushing)
	if w.Enqueue(r) {
		t.Fatal("writer accepted a record while shutdown was draining")
	}
	wg.Wait()
	// Let the writer drain without closing the barrier twice on a failed assertion.
	release <- struct{}{}
	if err := waitFor(t, ctx, closed); err != nil {
		t.Fatal(err)
	}
	got := w.Stats()
	if got.Enqueued+got.Dropped != capacity+1 || got.Written != got.Enqueued || got.SinkErrors != 0 || uint64(len(mem.Records())) != got.Written {
		t.Fatalf("stats: %+v", got)
	}
}

func TestSinksRejectInvalidRecordsAndCancelledWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := writerRecord(t)
	var buf bytes.Buffer
	mem := NewMemory()
	for _, sink := range []Sink{mem, JSONL(&buf)} {
		if err := sink.Write(ctx, []Record{r}); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled sink: %v", err)
		}
		if err := sink.Write(t.Context(), []Record{{}}); !errors.Is(err, ErrInvalidRecord) {
			t.Fatalf("invalid record: %v", err)
		}
	}
	if len(mem.Records()) != 0 || buf.Len() != 0 {
		t.Fatal("rejected writes were retained")
	}
	if err := mem.Write(t.Context(), []Record{r}); err != nil {
		t.Fatal(err)
	}
	mem.Records()[0] = Record{}
	if mem.Records()[0] != r {
		t.Fatal("snapshot mutation changed memory sink")
	}
	if err := JSONL(failedWriter{}).Write(t.Context(), []Record{r}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("wrapped I/O error: %v", err)
	}
}
