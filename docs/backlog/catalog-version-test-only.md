---
worth: later
where: src/service/internal/catalog/catalog.go:34
added: 2026-12-13
---
# `Catalog.Version` has no production caller

`(*Catalog).Version` is used only in `catalog_test.go` and `cmd/router/catalogs_test.go`. It is exported, so
staticcheck U1000 does not flag it. Either show the loaded catalog version in `/readyz` or the load log, or
remove the method and its assertions.

Unknown: do operators need the catalog version at runtime for Phase 3 rollouts? Decide when the Phase 3
operations runbook is written.
Found by the 2026-12-13 repository audit.
