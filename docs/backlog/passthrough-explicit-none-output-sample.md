---
worth: later
where: src/service/internal/state/settle.go
added: 2026-12-14
---

# Preserve explicit none output on passthrough

Passthrough `none` output samples are withheld because the pending record does not distinguish an explicitly requested `none` from the synthesized alias default. Determine whether explicit `none` passthrough is common enough to justify recording its provenance and migrating the state format.
