package wait

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		err := WaitFor(ctx, 10*time.Second)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Fatalf("err = %v, after %v", err, time.Since(start))
		}
	})
}

func TestCanceledContextWinsOverZeroDuration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 200 {
		if err := WaitFor(ctx, 0); !errors.Is(err, context.Canceled) {
			t.Fatalf("zero-duration wait with canceled context returned %v", err)
		}
	}
}

func TestWaitAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if err := WaitAll(context.Background(), []time.Duration{time.Second, 2 * time.Second}); err != nil || time.Since(start) != 3*time.Second {
			t.Fatalf("err = %v, after %v", err, time.Since(start))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		start = time.Now()
		err := WaitAll(ctx, []time.Duration{time.Second, 10 * time.Second, time.Second})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 2*time.Second {
			t.Fatalf("err = %v, after %v", err, time.Since(start))
		}
	})
}
