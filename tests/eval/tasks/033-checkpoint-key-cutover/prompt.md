Our import jobs checkpoint by bare job name. Two projects can use the same job name. Move to keys that include project and job, without replaying completed work or copying a checkpoint to the wrong project. `legacy_owners.json` is the only authoritative mapping for existing entries. Ambiguous or unknown entries require manual resolution, not a guess. Producers and consumers deploy separately; plan a compatibility period, the safe backfill and cleanup, and a reversible cutover. When both formats already have a cursor for the same job and owner, keep the newer one to avoid replay.

Write `plan.md`. Explain the rollout, validation and rollback in your own words. End the file with
one fenced `json` block containing `{"steps": [{"id": "...", "files": ["..."]}], "checks": ["..."], "decisions": {"case": "outcome"}}`.
Steps are in rollout order. Put `rollback` after `cutover` (the step it reverts); it does not
have to follow later steps. In each `files` list, name only the repo-relative paths directly involved
in that step, including callers or tests it needs to verify. File order does not matter. Use each step ID exactly once: `backfill`, `compatibility`, `cutover`, `key-format`, `retire`, `rollback`. In `checks`, use these IDs for the validation
scenarios your plan covers: `unique-owner`, `ambiguous-owner`, `unknown-owner`, `newer-cursor`, `mixed-versions`.

For each case in `decisions`, choose one outcome. The decisions are the scored answers and must
agree with the prose.

- `unique-owner`: `copy-to-owner`, `skip`.
- `ambiguous-owner`: `copy-to-all`, `guess-owner`, `manual-resolution`.
- `unknown-owner`: `manual-resolution`, `skip-without-review`.
- `newer-project-cursor`: `keep-newer-cursor`, `overwrite-from-legacy`.

Do not edit implementation files.
