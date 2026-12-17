Implement the ring buffer in `ring.go`.

- `New(capacity int) *Ring` panics when `capacity` is not positive.
- `Push(v int) (evicted int, ok bool)` appends a value. When the buffer is
  full, the oldest value is dropped and returned with `ok == true`. Otherwise
  `ok` is false.
- `Items() []int` returns the values from oldest to newest. The caller may
  modify the returned slice without changing the buffer.
- `Len() int` returns the number of stored values.
