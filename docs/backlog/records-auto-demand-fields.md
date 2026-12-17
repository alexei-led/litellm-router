---
worth: yes
where: src/service/internal/records/record.go
added: 2026-12-11
---

# Decision records have no Auto demand fields

`records.Record` has an `auto` route slot (`src/service/internal/records/record.go:212`), but no field for the raw Auto `demand`, the effective requirement, the demand outcome, or the accepted demand. Row 1.9b (#70) records only the Auto proposal (alias and effort), the served alias, and the existing rating, reason and cost fields. A schema change was out of scope for that row.

Without these fields, an offline replay or eval cannot explain why Auto moved or stayed. Add them to the records schema and the contract records section, then fill them in `flow`. Then remove this file.
