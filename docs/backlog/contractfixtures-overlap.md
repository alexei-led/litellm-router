---
worth: later
where: src/service/internal/contractfixtures/load_test.go
added: 2026-12-13
---
# Two Go suites load the contract fixtures

`src/service/internal/contractfixtures` (seven test files, about 80 KB, its own loader) overlaps
`src/service/internal/contract/fixture/load_test.go` (`TestFixtureRoundTrip`, `TestFixtureWireAgreement`). Both
pass. One loader would remove the duplication.

Unknown: does each suite catch a fixture defect that the other misses? Compare their failure cases before
merging them.
Found by the 2026-12-13 repository audit.
