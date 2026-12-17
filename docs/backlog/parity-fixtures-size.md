---
worth: later
where: src/service/internal/policy/testdata/parity/auto.json
added: 2026-12-13
---
# Policy parity fixtures repeat data in every call

The four parity fixtures are 4.8 MB. `auto.json` (3.8 MB) repeats `legacyInput`, `golden`, `costInputs` and
`catalog` for each of its 1,001 calls. `auto-cost-model-divergence.json` is large because it is pretty-printed.
A shared catalog table and compact JSON would make them much smaller. `tools/parity/*.mjs` regenerates them
only from the external old-router checkout, so the `--check` mode cannot run in CI.

Unknown: does the size cost anything (clone time, test time, review noise)? If not, leave it.
Found by the 2026-12-13 repository audit.
