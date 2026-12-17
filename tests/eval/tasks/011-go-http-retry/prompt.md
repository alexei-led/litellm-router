Implement `Client.Get` in `client.go`.

The client calls `GET url` with the request context. It retries when the
transport returns an error, or when the status is 429, 500, 502, 503 or 504.
Other statuses are returned as-is with a nil error.

- `MaxAttempts` is the total number of attempts; values below 1 mean 1.
- Between attempts call `Sleep` with `100ms * 2 ** (attempt - 1)`, where
  `attempt` is the attempt that just failed. Do not sleep after the last
  attempt.
- When all attempts fail, return the last response body and status, plus an
  error that mentions the attempt count.
- If the context is done, return `ctx.Err()` without sleeping or making another attempt.

`Get` returns `(body []byte, status int, err error)`. On a transport error the
status is 0.
