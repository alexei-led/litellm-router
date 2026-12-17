The export timestamp is meant to describe the whole batch, but today the manifest and each row sample the clock independently. Plan a refactor to make a single UTC reading at the batch entry point and pass it to both outputs. Preserve standalone callers of `render_row` and `write_manifest` during the first release. The integration job must cover a run that crosses midnight and a rerun with a fixed clock. Do not implement it yet.

Write `plan.md`. Explain the rollout, validation and rollback in your own words. End the file with
one fenced `json` block containing `{"steps": [{"id": "...", "files": ["..."]}], "checks": ["..."], "decisions": {"case": "outcome"}}`.
Steps are in rollout order. Put `rollback` after `wire-batch` (the step it reverts); it does not
have to follow later steps. In each `files` list, name only the repo-relative paths directly involved
in that step, including callers or tests it needs to verify. File order does not matter. Use each step ID exactly once: `accept-timestamp`, `characterize`, `rollback`, `verify`, `wire-batch`. In `checks`, use these IDs for the validation
scenarios your plan covers: `standalone-calls`, `midnight-boundary`, `fixed-clock-rerun`.

For each case in `decisions`, choose one outcome. The decisions are the scored answers and must
agree with the prose.

- `batch-clock`: `one-reading-at-entry`, `one-reading-per-output`.
- `standalone-caller`: `keep-existing-call`, `require-timestamp`.
- `midnight-boundary`: `all-use-entry-time`, `use-each-output-time`.

Do not edit implementation files.
