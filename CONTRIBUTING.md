# Develop and test

Run commands from the repository root. Use the Go version in [go.mod](src/service/go.mod), Python from [.python-version](.python-version) with uv, and Node for the capability checks. The [Makefile](Makefile) pins the linters. CI and the Git hooks use the same targets.

## Where to make a change

| Path | Responsibility |
| --- | --- |
| [src/service](src/service/) | Go sidecar, routing policy, state and package tests |
| [src/adapter](src/adapter/router_adapter.py) | LiteLLM callback and Python tests |
| [api](api/openapi.yaml) | Sidecar HTTP schema and [shared test fixtures](api/fixtures/README.md) |
| [deploy](deploy/compose/README.md) | Local stack and [profile examples](deploy/personal/) |
| [tests/integration](tests/integration/README.md) | Gateway behavior with simulated upstreams |
| [tests/eval](tests/eval/README.md) | Fixed tasks for comparing routed and default models |
| [experiments](experiments/) | [Latency harness](experiments/perf/r1/) and [early probes](experiments/spike/) |

Before you change behavior, get owner approval for a separate [contract](docs/contract.md) PR. After it merges, update the shared fixtures and both consumers.

For the Go build and startup commands, see [Install](docs/guide/install.md#build-the-sidecar).

## Checks

| Command | What it runs |
| --- | --- |
| `make hooks-install` | Install the prek pre-commit and pre-push hooks once per clone. |
| `make lint` | Code, docs, workflows, Compose mounts and repository rules. |
| `make test-py` | Adapter tests on the minimum LiteLLM pin, Compose init and latency tooling tests. |
| `make test-go` | Go race tests and a separate Redis latency check. |
| `make test-eval` | Each starter must fail and each reference solution must pass. No model calls. |
| `make check-fast` | Lint, the three suites above, offline end-to-end controls and capability checks. |
| `make test-integration` | Recreate the local Compose stack with and without the adapter. |
| `make check` | Fast checks plus gateway integration. |

For Go tests, set `REDIS_URL` to database 15 on a disposable loopback Redis. Never point it at shared state. The pre-push hook skips Go tests if the variable is absent. CI supplies Redis. Push one ref at a time. The hook receives only the first range.

Reserve the Docker ports and subnets before running integration or performance tests. Do not remove shared volumes.

Use `make lint-secrets` to scan Git history with redaction. Never commit credentials or captured user requests.

## Validation evidence

- For [live checks](tests/integration/live/README.md), confirm the owner approval covers each real endpoint, the request budget, and retries. Report preflight and configured mode separately from end-to-end results; health alone does not prove a provider or classifier worked.
- For [R1 latency](docs/gates/README.md#release-gate-r1-latency), qualify the baseline at the target rate before comparing overhead. Follow the [R1 method](docs/validation/r1.md#reproduce) for host power, arm order and pairing. Exclude runs that overlap sleep, lack a required close marker, or have incomplete paired data. Keep diagnostic arms and report-only rates out of the gate verdict.
- Record the host, versions, time window and exact arms. Retain raw evidence outside the checkout and commit only sanitized summaries with checksums. Mark unexercised behavior **NOT CHECKED**. Loopback fixtures do not prove production capacity.

## Handoff

Put out-of-scope findings in `docs/backlog/`, one file per item using the existing frontmatter. Give them to the manager for a backlog-only PR. For progress reports, list tasks, owners, expected results and statuses in a table. Highlight items that need the owner.

## Update the LiteLLM pin

Change these items together:

1. Update both matrices in [CI](.github/workflows/ci.yml).
2. Update the [Compose image tag and digest](tests/integration/compose-latest.yaml).
3. Set `_LATEST_TESTED_LITELLM_VERSION` in [the adapter](src/adapter/router_adapter.py).

Compare the tagged source with the [compatibility audit](docs/validation/litellm-range.md). Both Python and integration tests must pass on both pins.
