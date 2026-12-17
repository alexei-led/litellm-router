`WaitFor` and `WaitAll` in `wait.go` must stop early when their context is
done. The test that uses a short deadline fails because `WaitFor` sleeps for
the full duration and returns nil.

Requirements:
- `WaitFor(ctx, d)` returns `ctx.Err()` when the context ends before `d`;
  otherwise it returns nil after `d`. An already cancelled context takes
  precedence over a zero duration.
- `WaitAll(ctx, ds)` stops at the first error, including a cancelled
  context, and returns it.
