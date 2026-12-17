---
worth: yes
where: docs/gates/README.md:27
added: 2026-12-15
---
# The memory-store continuation p99 gate is not measured anywhere

The Go sidecar gate says "Continuation p99 with the memory store in CI: less than 2 ms". CI runs
`make test-go` (`.github/workflows/ci.yml:123`, `Makefile:84-87`), which has no memory timing step.
`BenchmarkRouteMemory` (`src/service/internal/flow/fixture_test.go:301-315`) times new asks, not
continuations, and the board cites it as the gate evidence (`docs/team/board.md:283`).

D69 (PR #196) added a Commit on pinned Auto continuations. Its local full-HTTP continuation timing was
p99 0.454 ms at concurrency 1, 1.916 ms at concurrency 8 and 5.587 ms at concurrency 32. The gate text
does not say which concurrency applies, so the headroom is unknown. Add a continuation benchmark to CI and
state the concurrency in the gate.
