Implement the pool in `pool.go`.

- `New(limit int) *Pool` panics when `limit` is not positive.
- `Go(fn func() error)` runs `fn` in a new goroutine, but at most `limit`
  calls run at the same time. `Go` blocks while the pool is full.
- `Wait() error` waits for every started call and returns the joined errors
  (`errors.Join`), or nil when all succeeded.

Only call `Wait` after submissions have finished.
