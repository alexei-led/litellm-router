---
worth: yes
where: src/service/internal/catalog/model.go:52
added: 2026-12-14
---
# An unrated effort inherits its model's route rank, so cheap efforts look strong

`CapabilityFor` falls back to one `TierCapability` per model, whatever the effort (contract line 1133). A model that a `high` route names gets rank 3 for every unrated effort, including `low`. In the 2026-12-14 router experiment the work catalog rated Opus only at `high` and `max` (2.5). Auto then chose Opus@`low`, rated 3 by the fallback, over Opus@`high`; it also chose GPT 6.2 Sol@`low` at rank 2 from the `code.medium` activity route. Opus@low then served 29 of the balanced arm's coding requests and $4.15 of its $7.46. Options: scope the fallback to the effort the route names, rank an unrated effort no higher than the nearest rated effort above it, or reject a catalog that lists an effort without a rating. Each changes contract behavior, so it needs an owner decision. A load-time warning that lists unrated efforts would help now.
