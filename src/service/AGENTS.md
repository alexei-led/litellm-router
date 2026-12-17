# Go service

- Change the service only for an approved reason. For package boundaries and purity, use the fitness tests in `make test-go`.
- Justify new pinned modules in the PR body. Inject clocks, randomness, credentials and clients instead of adding mutable package state.
- For CAS retries, force the interleaving and check the record that wins. For policy rules shared by Table and Auto, test both engines.
- Report touched-package coverage against the [Go sidecar gates](../../docs/gates/README.md#go-sidecar). Do not treat race timings as gate evidence.
- The committed parity fixtures run with the Go suite. Regeneration against the previous router needs its read-only checkout; do not claim parity was regenerated if you only ran the fixtures.
