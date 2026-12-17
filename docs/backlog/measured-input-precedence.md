---
worth: later
where: src/service/internal/state/settle.go
added: 2026-12-13
---

# Prefer measured input over the character estimate

D60 (#167) counts tool definitions and full system text, but the move cost and context fit still use a four-code-points-per-token estimate. Preserve cache-write usage in `CacheObservation` and evaluate last-success measured input precedence. Open: whether the measured value is fresh enough across a changed tool set to beat the estimate; needs a state and contract change.
