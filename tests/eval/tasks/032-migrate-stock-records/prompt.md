The existing warehouse export uses `qty` alone. We need v2 (`on_hand` and `reserved`), with old consumers and new consumers deployed independently. There is no maintenance window. During the compatibility window, `qty` remains the available count `on_hand - reserved`. Plan conversion of existing records, how the reader switches, cleanup, and what rollback looks like after the switch. During staged rollout, both old and new readers must see the same available count. Legacy rows have no known reservations. After legacy-field retirement, rollback must also support rows written without `qty`.

Write `plan.md`. Explain the rollout, validation and rollback in your own words. End the file with
one fenced `json` block containing `{"steps": [{"id": "...", "files": ["..."]}], "checks": ["..."], "decisions": {"case": "outcome"}}`.
Steps are in rollout order. Put `rollback` after `switch-reader` (the step it reverts); it does not
have to follow later steps. In each `files` list, name only the repo-relative paths directly involved
in that step, including callers or tests it needs to verify. File order does not matter. Use each step ID exactly once: `backfill`, `expand`, `retire-legacy`, `rollback`, `switch-reader`. In `checks`, use these IDs for the validation
scenarios your plan covers: `old-row`, `mixed-versions`, `reserved-stock`, `rollback-with-new-writes`.

For each case in `decisions`, choose one outcome. The decisions are the scored answers and must
agree with the prose.

- `legacy-row`: `qty-as-on-hand-zero-reserved`, `qty-as-reserved-zero-on-hand`.
- `dual-write-qty`: `on-hand`, `on-hand-minus-reserved`.
- `rollback-after-retirement`: `restore-qty-before-old-readers`, `switch-readers-first`.

Do not edit implementation files.
