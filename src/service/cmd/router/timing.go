package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"time"
)

type timingEvent struct {
	kind, attemptID string
	ns              int64
}

type timingLog struct {
	origin  time.Time
	events  chan timingEvent
	stop    chan struct{}
	done    chan error
	dropped atomic.Uint64
}

func newTimingLog(out io.Writer, origin time.Time) *timingLog {
	t := &timingLog{origin: origin, events: make(chan timingEvent, 4096), stop: make(chan struct{}), done: make(chan error, 1)}
	go t.write(out)
	return t
}

func (t *timingLog) observe(kind, attemptID string, at time.Time) {
	// Anchor each process's monotonic deltas to a common wall-clock epoch
	// at startup, so samples from the two replicas can be joined.
	event := timingEvent{kind, attemptID, t.origin.UnixNano() + at.Sub(t.origin).Nanoseconds()}
	select {
	case t.events <- event:
	default:
		t.dropped.Add(1)
	}
}

func (t *timingLog) write(out io.Writer) {
	buffer := bufio.NewWriter(out)
	write := func(e timingEvent) {
		// The buffer retains the first write error and returns it on Flush.
		_, _ = fmt.Fprintf(buffer, "%s\t%s\t%d\n", e.kind, e.attemptID, e.ns) // The in-memory writer cannot fail.
	}
	for {
		select {
		case e := <-t.events:
			write(e)
		case <-t.stop:
			for {
				select {
				case e := <-t.events:
					write(e)
				default:
					t.done <- buffer.Flush()
					return
				}
			}
		}
	}
}

func (t *timingLog) close(out io.Closer, logger *slog.Logger) error {
	close(t.stop)
	if err := errors.Join(<-t.done, out.Close()); err != nil {
		return fmt.Errorf("close timing log: %w", err)
	}
	logger.Info("timing log closed", "dropped", t.dropped.Load())
	return nil
}
