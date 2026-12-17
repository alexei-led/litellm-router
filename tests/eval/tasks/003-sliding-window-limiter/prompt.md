Implement `SlidingWindowLimiter` in `limiter.py`.

The constructor receives `limit` (positive int), `window_seconds` (positive
number) and `clock` (a callable returning the current time in seconds, never decreasing). Raise
`ValueError` from the constructor for a non-positive limit or window.

`allow()` returns `True` while fewer than `limit` accepted calls fall in the
half-open window `(now - window_seconds, now]`, and records the accepted call
at `now`. It returns `False` otherwise and records nothing.
