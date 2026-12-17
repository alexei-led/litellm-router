package fetchall

import "sync"

func FetchAll(fns []func() error) error {
	var first error
	var once sync.Once
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Add(1)
		go func(f func() error) {
			defer wg.Done()
			if err := f(); err != nil {
				once.Do(func() { first = err })
			}
		}(fn)
	}
	wg.Wait()
	return first
}
