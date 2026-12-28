# Local provider access

## Profiles

| Profile | `CLAUDE_CONFIG_DIR` | Claude subscription | `ANTHROPIC_BASE_URL` | Virtual key metadata |
| --- | --- | --- | --- | --- |
| [Personal](../../deploy/personal/personal.example.json) | `~/.claude` | Max | `http://127.0.0.1:4000` | `tenant_id: personal` |
| [Work](../../deploy/personal/work.example.json) | `~/.claude-team` | Enterprise | `http://127.0.0.1:4100` | `tenant_id: work` |

Select the launcher for the profile. Each has a separate login, virtual key and catalog. No fallback crosses profiles. See [alias selection](configure.md#local-profiles).

## Upstreams

| Provider | [Personal](../../deploy/personal/litellm.personal.example.yaml) | [Work](../../deploy/personal/litellm.work.example.yaml) |
| --- | --- | --- |
| Claude | Direct to `api.anthropic.com` | `work.json` on `:43172` to gateway `/anthropic` |
| OpenAI via Codex | `codex-personal.json` on `:43174` uses `~/.codex`, including Luna | `work.json` on `:43172` uses `~/.codex-work`, without Luna |
| DeepSeek | `personal.json` on `:43171` supplies the direct API key | Valar |
| GLM | Direct to `https://api.z.ai/api/anthropic` with `ZAI_API_KEY` | Valar |
| Kimi | None | Valar |

A relay is a local `claude-proxy` listener. LiteLLM uses `host.docker.internal`. Before live use, make sure that the container can connect to each loopback listener. Use fixed ports and matching `Host` headers. For each managed relay, set `runtime.managed_fixed_endpoint: true` (`claude-proxy` v0.6.4, `docs/configuration.md:30,85-87`).

- Get permission before work Codex bypasses the gateway. Its relay converts Messages to Responses for `chatgpt.com`.
- For direct DeepSeek, start Claude Code with `ENABLE_TOOL_SEARCH=false`. DeepSeek rejects `tool_definition` blocks with `422 unknown variant`.
- For personal Compose, set `PERSONAL_RELAY_KEY_FILE`, `CODEX_PERSONAL_RELAY_KEY_FILE` and `ZAI_API_KEY_FILE` to private file paths.

Direct z.ai Messages, access to both z.ai models and the current Claude Code auto-mode probe model are **NOT CHECKED**. The probe is not a router target.

### Valar on the work profile

The [work catalog](../../deploy/personal/work.example.json) pairs each Valar model with two deployments in one signature domain:

| Order | Relay | Credential |
| --- | --- | --- |
| Primary | `work-sso.json` on `:43176` | Valar CLI login |
| Fallback | `work.json` on `:43172` | Valar API key |

Both relays use a locally configured gateway. After fallback, the session can stay on the key deployment. Only the owner can sign in with `valar login`. The login lasts up to 28 days without automatic renewal. Do not share it.

## Credential scope

Claude Code sends two credentials. Do not send the Claude login to a non-Claude target.

| Header | Purpose |
| --- | --- |
| `x-litellm-api-key` in `ANTHROPIC_CUSTOM_HEADERS` | Authenticate the virtual key at LiteLLM. |
| `Authorization` | Authenticate the Claude subscription on permitted deployments only. |

Set proxy variables only for the child process. Exclude `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` and local `apiKeyHelper` configuration. They can replace the login.

The `anthropic/` prefix also identifies non-Claude Messages deployments. It does not authorize use of the Claude login. The [deployment hook](../../src/adapter/router_adapter.py) filters credentials on each primary and fallback call, even on unchanged requests. See [deployment configuration](configure.md#client-credential), [credential rules](../contract.md#client-credential-scope) and the [isolation test](../../tests/integration/cases/test_fallback.py).

LiteLLM sends each relay its own `X-Claude-Proxy-Key`. The relay supplies the provider credential. For direct z.ai, LiteLLM reads the mounted key at startup.

## Classifiers

Both examples select Jev. A Valar relay login does not configure a classifier. See [classifier credentials](configure.md#classifiers) and the [optional Valar mount](configure.md#valar-sign-in).

## Costs and limits

Auto counts zero additional USD for eligible personal Max and Codex Pro routes. Give each plan a separate quota `account`. A hold excludes its models from selection, but the alias default can still serve. All work routes and other personal routes use credits. See [billing rules](../contract.md#10-auto-engine-details).

- Claude Opus 5.6 and Sonnet 5.6 in both examples use `cache.effortScope: separate`. [Per-message effort](../contract.md#53-patch-ops) (D66) covers the 5.5 models only, so a change of effort on a 5.6 route changes the top-level value and can miss the prompt cache.
- The work catalog uses the same prices for base and `-fast` variants. Actual Valar rates and `-fast` premiums are **NOT CHECKED**.
- For OpenAI credit routes with more than 272,000 input tokens, the catalog applies 2× to input and output. This overestimates the 1.5× output rate.
- Direct DeepSeek uses peak prices and a weekday UTC schedule for off-peak discounts. The schedule has no holiday exceptions. LiteLLM lists base rates.

## Before live use

The owner must decide whether [Anthropic terms](https://code.claude.com/docs/en/legal-and-compliance) permit a local proxy for one person. Do not use another person's subscription credentials. Keep [private files](configure.md#live-override-layout) outside the repository.

Get owner approval for the request budget. Notify the gateway owners before work tests. Use the [personal procedure](../../tests/integration/live/README.md#runbook) or [work procedure](../../tests/integration/live/README.md#work-profile-runbook).
