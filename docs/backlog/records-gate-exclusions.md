---
worth: later
where: src/service/internal/records/record.go
added: 2026-12-15
---

# Decision records do not name the candidates a gate excluded

With no eligible pin, §10 excludes over-cap explicit candidates before selection (`docs/contract.md:1269`), and context
fit, compatibility and holds exclude others (`docs/contract.md:1249`). The decision record keeps only the final
`primary_reason`, `secondary_reasons`, `cost.move_usd`/`stay_usd`, `auto` and `selected`. It does not say which
candidates a gate excluded or which gate did it. No such field exists in `src/service` (checked 2026-12-15).

Found in the D70 synthetic replay (`_briefs/reports/w-ctx-size-impl.md:28`): on balanced hard turns 22, 25 and 26 the
capped proxy selection went Opus → Sonnet, and the output cannot tell whether `cashCapUsd` 2 or context fit caused it.

Value is open: the tuned-proxy pair on D69+D70 will estimate the gate per turn offline (cold write against
`cashCapUsd`, input plus `max_tokens` against 80% of `contextWindow`). If that estimate shows the cap blocking Opus on
hard turns, raise this item and `cashCapUsd` with the owner together. Adding the field is a contract records change
(owner decision). Related: `records-auto-demand-fields.md`.
