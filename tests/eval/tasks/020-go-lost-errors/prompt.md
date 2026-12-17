`FetchAll` in `fetchall.go` runs all functions and must report every
failure. `go test ./...` fails because later errors disappear.

Requirements: keep concurrent execution, skip no function, leak no goroutines, and
return a result that
matches each failed function's error with `errors.Is`. Return nil when every
function succeeds.
