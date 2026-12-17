package wait

import (
	"context"
	"time"
)

func WaitFor(ctx context.Context, d time.Duration) error {
	time.Sleep(d)
	return nil
}

func WaitAll(ctx context.Context, ds []time.Duration) error {
	for _, d := range ds {
		if err := WaitFor(ctx, d); err != nil {
			return err
		}
	}
	return nil
}
