Plan how to rename `--out` to `--output` without breaking scheduled jobs. Ship compatibility for one release before removing the old flag. Cover a rollback of the removal. Plan only.

Write `plan.md`. Explain the rollout, validation and rollback in your own words. End the file with
one fenced `json` block containing `{"steps": [{"id": "...", "files": ["..."]}], "checks": ["..."], "decisions": {"case": "outcome"}}`.
Steps are in rollout order. Put `rollback` after `remove` (the step it reverts); it does not
have to follow later steps. In each `files` list, name only the repo-relative paths directly involved
in that step, including callers or tests it needs to verify. File order does not matter. Use each step ID exactly once: `compatible`, `migrate`, `remove`, `rollback`. In `checks`, use these IDs for the validation
scenarios your plan covers: `legacy-flag`, `new-flag`, `scheduled-job`.

For each case in `decisions`, choose one outcome. The decisions are the scored answers and must
agree with the prose.

- `compatible-parser`: `accept-both`, `new-only`, `old-only`.
- `removal-gate`: `after-compatibility-release`, `at-first-deploy`.
- `remove-rollback`: `restore-both`, `restore-old-only`.

Do not edit implementation files.
