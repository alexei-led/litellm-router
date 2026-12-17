package fetchall

import (
	"errors"
	"sync"
)

func FetchAll(fns []func() error) error {
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Add(1)
		go func(f func() error) {
			defer wg.Done()
			if err := f(); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}(fn)
	}
	wg.Wait()
	return errors.Join(errs...)
}
