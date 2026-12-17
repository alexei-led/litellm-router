---
worth: later
where: src/service/internal/policy/table.go:264
added: 2026-12-13
---
# Ordinary gateway fallbacks are selected without the cold-write cap

An affordable primary can stage a configured over-cap fallback because the ordinary fallback helper checks compatibility and holds, not price. Confirm whether §10 should cap the separately staged fallback when the primary is eligible and has not yet failed. Keep exact retry replay and Table's cap-checked stand-in search separate. Surfaced in D57 review round 2.
