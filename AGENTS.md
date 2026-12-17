# Work on the model router

The [Go sidecar](src/service/) picks a model and effort for the [LiteLLM callback](src/adapter/) to apply; Redis holds session state. See the [README](README.md) for the request flow.

## Commands

- Setup: `make hooks-install`. While editing: `make lint` or the [targeted tests](CONTRIBUTING.md#checks).
- Before review: `make check-fast` with disposable loopback Redis DB 15. `make check` adds Compose integration; coordinate Docker before running it.

## Rules the gates cannot decide

- The [contract](docs/contract.md) defines behavior, the [release gates](docs/gates/README.md) set acceptance, and the [architecture](docs/architecture.md) explains decisions. Read and cite the affected sections and [board decisions](docs/team/board.md).
- Get an explicit owner decision before changing contract behavior or weakening a numeric gate. Land contract changes in a separate PR and keep section numbers stable. The manager owns the board.
- Treat LiteLLM and previous router checkouts as read-only. Verify upstream claims with `git show <tag>:<path>` at the pinned tag; cite the file and line. Mark unchecked claims **NOT CHECKED** and say where you looked.
- Never display or commit real credentials. Use synthetic fixtures and read-only credential mounts for approved live runs. Get an owner-approved request budget before real provider or classifier calls; the owner runs login. Production work is PRs and runbooks unless the owner authorizes an apply.
- Test the failure path and include a positive control. For asynchronous absence assertions, wait for a drain or later marker before checking that no record was emitted.

## Review and handoff

- After the first push, merge `origin/main`; do not rebase or force push. Review with `git diff origin/main...HEAD`.
- Send out-of-scope findings to the manager as a [backlog item](docs/backlog/). Ask the manager before changing a file another worker owns. The manager reviews and merges; wait for green PR checks before reporting completion. See [handoff format](CONTRIBUTING.md#handoff).
