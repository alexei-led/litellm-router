package wait

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestWaits(t *testing.T) {
	if err := WaitFor(context.Background(), 10*time.Millisecond); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestCanceledWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := WaitFor(ctx, time.Minute); err != context.DeadlineExceeded {
			t.Fatalf("err = %v", err)
		}
	})
}
