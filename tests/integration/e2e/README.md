# Claude Code routing probe

From the repository root, use Git, uv, Docker Compose and `claude` on `PATH`. The tests used Claude Code 2.1.346. Each scenario uses a temporary Git repository and one session. The CLI uses `-p --verbose --output-format stream-json` and resumes the session for later prompts.

## Fake providers

Reserve the [Compose subnets](../../../deploy/compose/compose.yaml). Use `make e2e-local` for offline controls and a private `router-e2e-*` project. The launcher uses an isolated home and a synthetic key. It ignores `--launcher`. Cleanup removes only that project and its volumes.

For one scenario after setup, use `uv run --no-project python -m tests.integration.e2e.run --local cross`.

| Scenario                                             | Exercise                                                                                             |
| ---------------------------------------------------- | ---------------------------------------------------------------------------------------------------- |
| `matrix`                                             | Explore, plan, code, debug, review, ops and docs                                                     |
| `auto`, `auto-cost`, `auto-balanced`, `auto-quality` | Same review request under each `router/` alias                                                       |
| `cross`                                              | Read a file, then make new asks with tool history. The fixture moves from mock-a to mock-b and back. |
| `long`                                               | Run the matrix, issue `/compact` and require a lineage reset on the next ask                         |
| `subagent`                                           | Delegate to a read-only agent and require a `spawn` decision                                         |
| `all`                                                | Run all scenarios under one budget                                                                   |

## Work stack

**NOT CHECKED**. Only the owner can use the [work procedure](../live/README.md#work-profile-runbook). Get approval for the observer and budget first. Keep the gateway key cap. One call or a late charge can exceed the USD 5 default. The probe reads spend during and after prompts and passes the remaining budget to the CLI.

Do not mount the local overlay or delete the work volume. Never put keys in commands.

1. Match catalog aliases, deployments, team grants and key grants to the scenarios. Both `auto-balanced` and `all` require `router/auto-balanced`.
2. Copy the work override for this test.
3. Add `../../tests/integration/e2e:/e2e:ro` to `litellm-1.volumes` in the copy.
4. Replace the last entrypoint line with `exec python /e2e/observe.py /fixture/work_start.py work`.
5. Recreate the proxy and sidecar together with the test override.
6. Reserve the stack for the probe with complete logs from startup.

From a clean terminal with the work environment:

```sh
uv run --no-project python -m tests.integration.e2e.run --live cross \
  --catalog "$WORK_ROUTER_DIR/catalogs/work.json" --max-usd 5
```

The default launcher is `claude-llm work`. A custom `--launcher 'command profile'` must forward CLI arguments to the same gateway. Do not set extra session or trace headers.

After the probe, restore the original override even on error. Use `work up -d --force-recreate --wait router-1` to remove the observer.

## Read the result

Each `prompt.request` row joins spend, decisions and observations. The model is the catalog alias. Mode comes from the requested alias or catalog default. A dash means no rating. Notes compare capability with mode-adjusted tier rank, not full policy. The Table fixture has no capability scores.

| Observation | Interpretation |
| --- | --- |
| Missing join, failed request, CLI retry or unmatched tool ID | The probe fails. |
| Thinking ordinal from an unknown or different domain | The probe fails. |
| More or fewer than one native Messages send | The probe fails. LiteLLM 1.109.0 instrumentation covers `httpx.AsyncClient.send`, not transport reconnects or relay retries. |
| No provider change | No cross-provider evidence. A local pass cannot satisfy [live acceptance](../../../docs/gates/README.md#release-v030-acceptance). |

The work observer records status, stream completion, queue counts, thinking ordinals, tool pairs, salted tool ID hashes, session hash and decision ID. Only the local observer adds ingress and projected roles, destination leg and session-salted fingerprints of synthetic tool inputs and results.
