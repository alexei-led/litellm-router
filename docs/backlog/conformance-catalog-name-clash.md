---
worth: no
where: tests/integration/catalog/tenant-a.json
added: 2026-12-13
---
# Two different catalogs are named tenant-a.json

`tests/integration/catalog/tenant-a.json` and `deploy/compose/router/catalogs/tenant-a.json` have the same name but
different contents. The conformance catalog adds `router/pin-medium`, the Auto modes, `activityRouting` and a
classifier block. Both are intended fixtures with separate consumers (`tests/integration/compose.yaml`,
`experiments/perf/r1/run.py:113`, `docs/guide/install.md:55`).

Not fixed: the tenant name is the catalog key, so a rename changes fixture identity for confusion alone.
Found by the 2026-12-13 repository audit.
