# Paired evaluation tasks

Compare `router/auto` with a fixed default on [50 approved tasks](../../docs/team/board.md#phase-2-adapter-and-conformance). Count passed tasks, not turns. The tier describes expected difficulty. Never send it to the router.

## Add a task

Use `tasks/NNN-short-slug/` with plain files only. Limit each task to 200,000 bytes.

| Path | Purpose |
| --- | --- |
| [`task.json`](task-format.json) | ID, limits, turns and follow-ups |
| `prompt.md` | First request |
| `repo/` | Starter files |
| `solution/` | New or replacement files at their final paths |
| `check/check.sh` | Private tests of behavior or structured facts |

State each scored requirement in a prompt or starter file. Do not compare solution text.

## Validate locally

Use `make test-eval` from the repository root. It makes no provider calls. The starter must fail and the reference overlay must pass within 60 seconds per check.

## Runner contract

Use identical inputs and limits for each [paired run](../../docs/gates/README.md#phase-4-paired-evaluation-then-live). The validator is not a sandbox.

1. Give the agent a new, isolated workspace with no access to the other run.
2. Copy only the contents of `tasks/<id>/repo/` into the workspace.
3. Deny the agent access to the task ID, metadata, private check, reference solution and evaluation checkout.
4. Send the exact contents of `prompt.md` as the first user message.
5. After each response, send the next `followups` message, if present, in the same session and workspace.
6. Stop the agent after the final response.

`turns` counts user messages. `timeLimitMinutes` covers the entire run. Grade an isolated copy with `sh /absolute/path/to/check/check.sh /absolute/path/to/workspace`. Only exit 0 passes. Timeouts fail. Never return grading output to the agent.
