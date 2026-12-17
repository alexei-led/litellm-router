package wait

import (
	"context"
	"time"
)

func WaitFor(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func WaitAll(ctx context.Context, ds []time.Duration) error {
	for _, d := range ds {
		if err := WaitFor(ctx, d); err != nil {
			return err
		}
	}
	return nil
}
