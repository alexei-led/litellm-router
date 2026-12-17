# Live provider tests

**NOT CHECKED** for the full work profile. See [personal results](../../../docs/validation/phase-2.md) for the scope of the 2026-12-12 tests.

Do not use CI or the synthetic Compose fixture for real requests. Keep credentials in private files. Do not save prompts, keys or receipts in test records.

## Runbook

Use one Mac for one user. Do the personal checks before the [work checks](#work-profile-runbook). The personal checks exclude work inference and Valar generation. They do not satisfy [E7](../../../docs/gates/README.md#prerequisites).

### Limits for both profiles

Only the owner signs in and sends live provider requests. Before live provider or classifier tests, get owner approval for the request budget. Use only synthetic text.

Before startup, include startup and idle [classifier warm-up](../../../docs/guide/operate.md#classifier-startup) in the approved request budget for each replica. Before the first real rating, only the startup warm-up can send a classifier request. Allow up to 30 idle probes per active classifier client per replica after each period of use. Each real rating starts a new 30-minute window.

LiteLLM applies `max_budget: 150` USD per virtual key at API list prices, not subscription rates. The monthly limit is 3,000 USD per user ([board](../../../docs/team/board.md), D7, D37, D38). Do not create another key to bypass a limit.

1. Reserve a separate Compose project, subnet and Postgres volume for each profile.
2. Keep each `live.env` and virtual key with the corresponding Postgres volume.
3. Do not share or commit the [private files](../../../docs/guide/configure.md#live-override-layout).
4. Use `docker compose config` only with `--quiet`.
5. Do not inspect container environments.
6. Do not enable debug logging.
7. Do not start the fixture ingress.

`live.env` contains only generated local credentials. Compose gives the classifier `env_file` values only to the sidecar without copying the file. Docker administrators can see container environment values.

### Personal stack

Unlike the 2026-12-12 setup, both [current profiles](../../../docs/guide/configure.md#local-profiles) require relay key files. Only the personal profile requires a direct z.ai key file. It does not require a Valar login.

Use Docker Desktop, Compose 5.8.1 or later, `jq` and cached pinned images. Do not overwrite an existing setup.

1. Make sure that Ollama on the Mac has `qwen3.5:9b`.
2. Set `PERSONAL_RELAY_KEY_FILE`, `CODEX_PERSONAL_RELAY_KEY_FILE` and `ZAI_API_KEY_FILE` to the private file paths.
3. From the repository root, create the private directory for the personal stack.

```sh
live="$HOME/.config/litellm-model-router"
(
set -eu
umask 077
mkdir "$live"
mkdir "$live/catalogs"
install -m 600 deploy/personal/compose.example.yaml "$live/compose.live.yaml"
install -m 600 deploy/personal/litellm.personal.example.yaml "$live/litellm.personal.yaml"
install -m 600 deploy/personal/personal.example.json "$live/catalogs/personal.json"
install -m 700 deploy/personal/claude-personal.example.sh "$live/claude-personal"
openssl rand -hex 32 > "$live/router-hmac"
printf 'POSTGRES_PASSWORD=%s\nLITELLM_MASTER_KEY=sk-local-%s\n' \
  "$(openssl rand -hex 24)" "$(openssl rand -hex 24)" > "$live/live.env"
)
```

For the optional [Valar classifier sign-in](../../../docs/guide/configure.md#valar-sign-in), mount the CLI directory read-only. The directory mount lets the router see replacements of `config.json`. The router reads only the file that `VALAR_SSO_FILE` names.

1. Replace `/path/to/existing/claude-model-router/.env` with the path to the existing classifier file.
2. If the subnet conflicts with another project, select an unused subnet and a corresponding address.
3. Start only `ollama-forwarder` and its dependencies.

```sh
export CLAUDE_MODEL_ROUTER_ENV=/path/to/existing/claude-model-router/.env
export PROXY_1_SUBNET=172.30.244.0/24 PROXY_1_ADDRESS=172.30.244.2
personal() {
  docker compose -p router-live-personal --env-file "$live/live.env" \
    -f deploy/compose/compose.yaml -f "$live/compose.live.yaml" "$@"
}
personal config --quiet
personal up --build --pull never --wait --wait-timeout 180 ollama-forwarder
```

Make sure that Compose publishes only `127.0.0.1:4000`. The proxy and sidecar use `egress` for external connections. The [Ollama forwarder](../../../docs/guide/configure.md#ollama-forwarder) listens only in the network namespace that they share.

### Provision once

On a new personal stack, create one virtual key with `tenant_id: personal`. The [script](../../../deploy/personal/provision-key.py) creates a local team and an internal user. The key permits only the specified models and Messages routes.

```sh
if [ ! -e "$live/personal.key" ]; then
  if (umask 077; personal exec -T litellm-1 python - \
      < deploy/personal/provision-key.py > "$live/personal.key.new"); then
    mv "$live/personal.key.new" "$live/personal.key"
  fi
fi
```

### Run the checks

#### L2: Credential scope

1. Use a separate Compose project and subnets for the [synthetic integration stack](../README.md).
2. Do not apply the personal override to that project.
3. Select the credential cases with `-k client_credentials_stay_on_claude_deployments`.

#### L3: Connections and logs

Do not send HTTP to the work relay. Do not save raw logs as evidence.

1. From `ollama-forwarder`, send `GET` to `http://127.0.0.1:11434/api/tags`.
2. Make sure that the list includes `qwen3.5:9b`.
3. Open a TCP socket to `host.docker.internal` on the available host relay port.
4. Close the socket.
5. Pass `personal logs --no-color` through a filter that reports only counts.
6. Make sure that the filter finds no Claude or Valar tokens, bearer strings or JWTs.
7. Make sure that it finds no smoke prompts or connection URLs with credentials.

#### L4: Personal Claude login

The launcher sets proxy variables only for the child process. It excludes user and project configuration sources so that a local `apiKeyHelper` cannot replace the login.

Do not add `--bare`. It bypasses OAuth and Keychain. Do not select raw metadata, prompts or keys.

Owner only:

1. From a clean personal terminal, start `~/.config/litellm-model-router/claude-personal` once.
2. Make sure that the reply is `local proxy smoke passed.`
3. Count `LiteLLM_SpendLogs` rows with `model_group = 'claude-haiku-5-5'` and `metadata::jsonb ->> 'used_client_oauth_token' = 'true'`.
4. Make sure that the request added one matching row.
5. Do the [L3 log scan](#l3-connections-and-logs) again.

LiteLLM `v1.109.0` sets the flag in `litellm/proxy/litellm_pre_call_utils.py:2804`. It reads the flag for spend records in `litellm/proxy/spend_tracking/spend_tracking_utils.py:860`.

#### L6: Classifier advice

Use one new synthetic ask per client: `jev`, `clef`, `ollama` and `valar-joey`. The [signed route request](../../../deploy/personal/rate-once.py) does not call Claude. HTTP 200 alone does not prove advice or inference.

For Clef, add `classifier.clients.clef` to the private `catalogs/personal.json` with these values. Replace only `CLOUDFLARE_ACCOUNT_ID` in the endpoint. The other clients use the [approved Go definitions](../../../src/service/internal/catalog/classifier.go).

| Field | Value |
| --- | --- |
| `api` | `system-one` |
| `model` | `clef` |
| `key` | `CLOUDFLARE_API_TOKEN` |
| `timeoutMs` | `3000` |
| `endpoint` | `https://api.cloudflare.com/client/v4/accounts/CLOUDFLARE_ACCOUNT_ID/ai/run/@cf/cloudflare/clef` |

Do not retry automatically. For each client:

1. If the catalog overrides `classifier.timeoutMs`, remove the override before you change clients.
2. Set `classifier.active` to the client name in the mounted catalog.
3. Wait for the [catalog reload](../../../docs/guide/operate.md#reload-catalogs).
4. Send one new ask with `personal exec -T litellm-1 python - < deploy/personal/rate-once.py`.
5. Use `attempt_id` to find `classifier.outcome` and `rating` in the [decision record](../../../docs/guide/operate.md#records-and-logs).
6. For late advice, use the decision `scope_hash` to find `rr:s:{<scope_hash>}` in Redis.
7. Before the pending entry expires, read only `pend[attempt_id].r.tier` from the `pend` hash field.

The script sends no outcome, so the settled `rate` field does not normally contain this advice (`src/service/internal/state/commit.go:135-159`). `classifier.deadlineMs` cannot extend the [410 ms request limit](../../../docs/guide/operate.md#route-deadline) (`src/service/internal/server/server.go:26`). The router reserves time for state and the reply before it waits (`src/service/internal/flow/classifier.go:119-129`).

After the last client, restore `classifier.active` to `jev`.

Do not use `-v`. It deletes Postgres state, including the key record and spend data. Stop the personal stack with `personal down`.

## Work profile runbook

Before a work test, the owner must tell the gateway owners ([board](../../../docs/team/board.md), D37). The [limits for both profiles](#limits-for-both-profiles) apply. The work example is not E7 evidence.

Use the [work profile](../../../docs/guide/providers.md#upstreams) and the [alias rules](../../../docs/guide/configure.md#local-profiles). After state loss, [guard 4](../../../docs/contract.md#4-adapter-hooks-litellm-v11090-and-later) rejects thinking-off repair for the Haiku default. The adapter passes the request through unchanged.

### Set up the work stack

Use a local Docker context with a Unix socket and cached pinned images. Start in `~/Workspace/litellm-model-router`. `ce llm-work` uses the base Compose file there.

For an existing stack, remove `--tested-pairs` and its argument from the private override. Remove the `$WORK_ROUTER_DIR/tested-pairs.json` mount. Do not overwrite private files or share the personal volume.

For a new stack:

1. Make sure that port `4100` and subnet `172.30.245.0/24` are free.
2. Make sure that both [work relay keys](../../../docs/guide/providers.md#upstreams) are available.
3. Start only `router-1` and its dependencies.

```sh
export WORK_ROUTER_DIR="$HOME/.config/litellm-model-router/work"
export CLAUDE_PROXY_CONFIG_DIR="$HOME/.config/claude-proxy"
export CLAUDE_MODEL_ROUTER_ENV="$HOME/Workspace/claude-model-router/.env"
export PROXY_1_SUBNET=172.30.245.0/24 PROXY_1_ADDRESS=172.30.245.2
export WORK_ROUTER_UID="$(id -u)" WORK_ROUTER_GID="$(id -g)"
work() {
  docker compose -p router-live-work --env-file "$WORK_ROUTER_DIR/live.env" \
    -f deploy/compose/compose.yaml -f "$WORK_ROUTER_DIR/compose.work.yaml" "$@"
}
(
  set -eu
  umask 077
  mkdir -p "${WORK_ROUTER_DIR%/work}"
  mkdir "$WORK_ROUTER_DIR" "$WORK_ROUTER_DIR/catalogs"
  install -m 600 deploy/personal/compose.work.example.yaml "$WORK_ROUTER_DIR/compose.work.yaml"
  install -m 600 deploy/personal/litellm.work.example.yaml "$WORK_ROUTER_DIR/litellm.work.yaml"
  install -m 600 deploy/personal/work.example.json "$WORK_ROUTER_DIR/catalogs/work.json"
  openssl rand -hex 32 > "$WORK_ROUTER_DIR/router-hmac"
  printf 'POSTGRES_PASSWORD=%s\nLITELLM_MASTER_KEY=sk-local-%s\n' \
    "$(openssl rand -hex 24)" "$(openssl rand -hex 24)" > "$WORK_ROUTER_DIR/live.env"
  work config --quiet
  work up -d --build --pull never --wait --wait-timeout 180 router-1
)
```

Make sure that Compose publishes only `127.0.0.1:4100`. The override mounts both local relay keys read-only. These keys are not Valar credentials. LiteLLM sends each relay its own key. The relay supplies upstream credentials.

The relay supplies Claude token counts. For direct Valar requests, a relay 404 causes a local estimate without calibration. This estimate is not the provider count.

Create one private virtual key with `tenant_id: work` and the USD 150 list-price limit.

```sh
(
  set -eu
  umask 077
  key="$WORK_ROUTER_DIR/work.key"
  test ! -e "$key"
  tmp=$(mktemp "$key.XXXXXX")
  trap 'rm -f "$tmp"' EXIT
  work exec -T litellm-1 python - --tenant work < deploy/personal/provision-key.py > "$tmp"
  ln "$tmp" "$key"
)
```

### Optional relay headers

Keep relay-specific headers in the private `litellm.work.yaml` under the deployment's `extra_headers`. Native token counts do not use those headers. If the primary work relay needs an extra header for counts too, save one `X-Name: value` line in a private file (mode `0600`). In your private Compose override, mount the file read-only and set its container path:

```yaml
services:
  litellm-1:
    environment:
      WORK_RELAY_COUNT_HEADER_FILE: /run/relay/count-header
    volumes:
      - ${WORK_ROUTER_DIR:?set the private work stack directory}/count-header:/run/relay/count-header:ro
```

This header is used only on native token counts sent to the primary work relay. It does not replace the relay key. Leave the setting unset if no extra header is needed. Do not commit the header file, private proxy configuration or Compose override.

### Verify the work profile

#### L1 to L3: Policy, credentials and connections

Do not change managed policy without administrator approval. The launcher rejects a conflicting managed `ANTHROPIC_BASE_URL`.

1. For L1, make sure that managed policy permits the local `ANTHROPIC_BASE_URL`.
2. For L2, do the [synthetic credential check](#l2-credential-scope).
3. For L3, set `runtime.managed_fixed_endpoint: true` on each [managed relay](../../../docs/guide/providers.md#upstreams).
4. If the managed broker already serves the correct endpoint, use it instead of a second process.
5. Otherwise, start `claude-proxy --config "$HOME/.config/claude-proxy/work.json"` in one terminal.
6. For an inactive SSO relay, start `claude-proxy --config "$HOME/.config/claude-proxy/work-sso.json"`.
7. From the router checkout, open a TCP connection to each relay with this probe.

```sh
work exec -T litellm-1 python - <<'PY'
import socket

for port in (43172, 43176):
    with socket.create_connection(("host.docker.internal", port), 2):
        print(f"relay {port}: reachable")
PY
```

TCP connections do not prove relay authentication. If the relay returns HTTP 403 `Local request rejected.`, compare its port with the configured `Host` header. Examine the work logs for the [L3 patterns](#l3-connections-and-logs) with a filter that shows only counts.

#### L4: Work Claude login

Only the owner can do L4, L7 and L5. These requests can incur costs.

1. Sign in to the work Claude account.
2. If necessary, renew the Valar sign-in.
3. Send only one work Claude request. Put the prompt before `--tools` to prevent an argument error.

```sh
# L4: one work Claude smoke request; verify the actual served model and OAuth attribution.
claude-llm-work -p --max-turns 1 'Reply with exactly: work proxy smoke passed.' --tools ''
```

Identify the model that served the request. Make sure that LiteLLM recorded the client OAuth login.

#### L7: Moves between Claude and Valar

Before L7, make sure that the running stack uses the D57 policy and the migrated pair configuration.

Use one session for the three requests. The optional modes apply only to a new session.

1. Start with Claude with thinking enabled.
2. For the next new ask, use Valar GLM Flash.
3. For the last new ask, return to Claude.

```sh
# L7: Claude with thinking → Valar GLM Flash → Claude on successive new asks.
claude-llm-work
# Optional mode for a new launch:
CLAUDE_LLM_MODE=cost claude-llm-work
CLAUDE_LLM_MODE=quality claude-llm-work
```

Apply the [E7 criteria](../../../docs/gates/README.md#prerequisites) to both moves and the tool IDs in both directions. A DeepSeek turn does not satisfy the GLM check. Prompts do not force a move. HTTP 200 does not prove one.

#### L5: Valar effort levels

The probe sends one request per effort level (`low`, `high`, `max`) to each model: `valar-deepseek-sso` and `valar-glm-flash-sso`. The profile does not configure `none`, `medium` or `xhigh` for Valar.

The probe shows acceptance only. It cannot show the final request fields. For wire evidence, arrange capture at the approved destination before the first request.

1. Record only `thinking` and `output_config.effort`.
2. Never record authorization headers or request text.
3. Keep the key value out of command arguments.
4. Stop at the first error.

```sh
python3 - "$WORK_ROUTER_DIR/work.key" <<'PY'
import json
import sys
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import ProxyHandler, Request, build_opener

key = Path(sys.argv[1]).read_text().strip()
client = build_opener(ProxyHandler({}))
for model in ("valar-deepseek-sso", "valar-glm-flash-sso"):
    for level in ("low", "high", "max"):
        data = {
            "model": model,
            "max_tokens": 2048,
            "messages": [{"role": "user", "content": "Reply with OK."}],
            "thinking": {"type": "adaptive"},
            "output_config": {"effort": level},
        }
        request = Request("http://127.0.0.1:4100/v1/messages", json.dumps(data).encode(), headers={
            "Content-Type": "application/json",
            "anthropic-version": "2023-06-01",
            "x-litellm-api-key": f"Bearer {key}",
        })
        try:
            with client.open(request, timeout=120) as response:
                print(model, level, response.status)
        except HTTPError as error:
            raise SystemExit(f"{model} {level}: HTTP {error.code}; response withheld") from None
PY
```

Live Valar acceptance and E7 are **NOT CHECKED**. The [L5 sample](../../../docs/backlog/phase2-l5-valar-sample-scope.md) excludes the other Valar SSO models.

Do not use `-v`. It deletes the virtual key record and spend data. Stop the work stack with `work down`.

## Provider smoke sequence

Use one provider at a time with a priced alias and the matching effort map. For a mixed catalog, block both directions with `--denied-pairs` during isolation tests.

1. Send a synthetic ask through `/v1/messages`.
2. In the same session, send a tool result with the returned ID.
3. Make sure that the tool loop stays in its original signature domain.
4. Send a new ask with the original prefix.
5. Compare cache reads with gateway spend and decision records.

Include streaming and non-streaming calls. Record the served alias, native status, effort, thinking configuration, tool ID and cache usage. Use this sequence for Anthropic and approved Valar GLM deployments. Record unsupported levels.

For E7, restore the approved pair configuration. Apply [the acceptance criteria](../../../docs/gates/README.md#prerequisites) in both directions. E5 and E7 provide evidence, not catalog admission.
