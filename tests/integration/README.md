# Gateway integration tests

Reserve the [Compose stack](../../deploy/compose/README.md) for this suite. Keep the original `.env` with its database volume. Do not reuse another checkout's volume with new credentials.

From the repository root, use `make test-integration`. It recreates `router-local` without the adapter, then with the adapter, guardrails and a stream observer. The stack stays active.

## Coverage

The suite sends synthetic requests through ingress and compares the bodies at the simulated provider.

| Test file | What the tests examine |
| --- | --- |
| [Sessions](cases/test_sessions.py) | New asks, tool loops, compaction, pins, modes and changes between providers |
| [Messages](cases/test_messages.py) | Stream termination, guardrail order, unchanged request bodies after routing faults and protocols that bypass the adapter |
| [Faults](cases/test_faults.py) | Classifier errors and delays, denied aliases, guardrail replacements and lost outcomes |
| [Fallbacks](cases/test_fallback.py) | Failed attempts, effort fields and isolation of client credentials |
| [Runtime image](cases/test_runtime_image.py) | Presence of a CA certificate in the router image for HTTPS classifiers |
| [Log privacy](conftest.py) | Absence of prompt, metadata, key and receipt canaries in the logs of both configurations |

## Native stream probe

`test_native_stream_terminal` checks A and A:529 → B. The simulated provider pauses after content so the test can check the pending attempt before a normal stop, an SSE error or a client disconnect. It then waits for both the iterator and the post-adapter billing marker, in either order.

`litellm-1` uses the default adapter configuration. Even a clean stream must leave the Table attempt pending without an outcome there. Only the [test configuration](adapter/stream.json) on `litellm-2` opts in to the two synthetic native groups. Check a single success, the actual deployment, measured usage and Redis pin on a clean stream, and no success for errors or disconnects on either replica.

The invalid-stop cases check that the client receives the malformed, truncated or repeated stop without settlement. The duplicate fixture replays the real billing callback and counts enqueues before sidecar deduplication. [Adapter tests](../../src/adapter/tests/test_adapter_streams.py) force both callback orders. `test_native_http_fallback` checks the same enqueue observer against non-stream success and pre-open failure.

This extends the [E11 probe](../../experiments/spike/E11.md#native-terminal-probe-pr-67). It does not verify production settlement. [Contract §4](../../docs/contract.md#4-adapter-hooks-litellm-v11090-and-later) requires `message_stop` without an SSE error and the served group from the success log, not the client-visible alias. [§7.3](../../docs/contract.md#73-scripts) and [D69](../../docs/team/board.md) distinguish Auto selection from served-route settlement.

## Effort matrix

The levels are `none`, `low`, `medium`, `high`, `xhigh`, and `max`. These entries are for the synthetic catalog only.

| Target (provider leg)                   | Supported levels and checked wire shape                                           | Unsupported in this catalog              |
| --------------------------------------- | --------------------------------------------------------------------------------- | ---------------------------------------- |
| `route-small` (A, `synthetic-adaptive`) | `low`: adaptive thinking and `output_config.effort: low`                          | `none`, `medium`, `high`, `xhigh`, `max` |
| `route-big` (B, Opus 5.5)               | `low` and `high`: adaptive thinking with the corresponding `output_config.effort` | `none`, `medium`, `xhigh`, `max`         |
| `route-other` (C, Sonnet 5.5)           | `medium`: adaptive thinking and `output_config.effort: medium`                    | `none`, `low`, `high`, `xhigh`, `max`    |

Only A → B at `low` permits fallback. `test_low_effort_parity_across_eligible_hops` asserts `thinking` and `output_config` on both legs, with and without streaming. Both models must keep these fields.

## Tagged LiteLLM sources

All paths are relative to LiteLLM at `v1.109.0`.

- `litellm/proxy/proxy_server.py:1583-1594` and `litellm/proxy/types_utils/utils.py:44-62`: config load and local callback import for control and routed runs.
- `litellm/llms/anthropic/messages/native/transformation.py:542-628`, `litellm/llms/anthropic/chat/transformation.py:1660-1664,1715-1729`, and `litellm/constants.py:366,639`: native effort normalization and token budget.
- `litellm/router_python_core.py:9334-9356`, `litellm/router_utils/fallback_event_handlers.py:873-892`, `litellm/utils.py:1868-1880,2431-2443`, and `litellm/litellm_core_utils/exception_mapping_utils.py:627-632,684-696`: fallback and failure context.
- `litellm/proxy/proxy_server.py:10564-10577`, `litellm/proxy/utils.py:4730-4802`, and `litellm/llms/anthropic/messages/native/streaming_iterator.py:512-543,745-781`: iterator dispatch and billing callback. The extra stream observer records markers only.
- `litellm/proxy/anthropic_endpoints/endpoints.py:225-249`: a replacement can call the proxy failure hook and return HTTP 200.

See the [compatibility audit](../../docs/validation/litellm-range.md) for D73 iterator dispatch and detached billing at both pins.

## Limits

**NOT CHECKED** here: replacement policy beyond the failure hook, production disconnects and terminal order, [real providers](live/README.md) and [load](../../docs/validation/r1.md).

The pinned images determine the CI result. The scheduled and manual LiteLLM `main` job reports results separately. See the [Claude Code probe](e2e/README.md) for multi-turn sessions.
