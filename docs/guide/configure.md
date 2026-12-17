# Configure the router

![The proxy reads the LiteLLM file. The adapter and sidecar share a signing key. The sidecar reads catalogs, Redis and classifier inputs.](../img/guide/config-files.svg)

## LiteLLM

Before activation, make sure that [all gateway requirements](../contract.md#2-preconditions-on-the-gateway) hold. Production enforcement is **NOT CHECKED**.

Register the adapter first in [the proxy configuration](../../deploy/compose/litellm/config.yaml). The local launcher uses `CONFIG_FILE_PATH`.

```yaml
litellm_settings:
  callbacks:
    - router_adapter.proxy_handler_instance
```

| Item | Requirement |
| --- | --- |
| Routed alias | Set a nonzero price. A zero price bypasses budget checks. |
| Primary and fallback | Set `model_info.router_target: true`. Match `model_info.provider` and `model_info.domain` to the catalog. |
| Guardrails | Enforce all target guardrails on the alias. The adapter cannot add missing coverage. |
| Custom authentication | Set `general_settings.custom_auth_run_common_checks: true` or enforce equivalent alias admission. |
| Retries | Disable retries and cooldowns for router groups. Permit at most one fallback. |

The fixture sets `num_retries: 0`, `disable_cooldowns: true` and `max_fallbacks: 1` for the entire proxy. These values affect other groups. A per-request alternative is **NOT CHECKED**.

### Client credential

Set `model_info.client_credential: anthropic` only on Claude deployments that can receive the client login. The default, `none`, removes it. This rule applies to each hop. See [credential scope](providers.md#credential-scope).

## Adapter

Set `ROUTER_ADAPTER_CONFIG` to the JSON file path. The default is `/etc/router/adapter.json`. The file requires `key_file`. This example shows the default `service_url`:

```json
{
  "service_url": "http://127.0.0.1:8787",
  "key_file": "/run/secrets/router-hmac"
}
```

| Key field | If absent | Adapter field |
| --- | --- | --- |
| `user_id` | No routing | None |
| `metadata.tenant_id` | Default tenant or no routing | `default_tenant` |
| `team_id` | Default group or no group | `default_group` |

A null `team_id` also means no team. Invalid IDs cannot use defaults. Set a default tenant only if its catalog applies to every key without a tenant. See [identity rules](../contract.md#3-identity-and-scope).

To restrict routing, set `routed_aliases` to an explicit list such as `["router/auto", "gateway/auto"]`. Without a list, the adapter routes all `router/` names. Other names pass through unchanged.

`stream_success_groups` defaults to `[]`. It lists exact **served** gateway groups, not requested aliases or provider names. Leave it empty until [native stream verification](operate.md#native-stream-confirmation) passes for every deployment and fallback path.

## Router sidecar

| Flag                      | Default          | Use                                                                                                 |
| ------------------------- | ---------------- | --------------------------------------------------------------------------------------------------- |
| `--listen`                | `127.0.0.1:8787` | Listen address. The host must be `127.0.0.1`.                                                       |
| `--key-file`              | required         | Current HMAC key file.                                                                              |
| `--previous-key-file`     | none             | Previous HMAC key file, during [key rotation](operate.md#rotate-the-hmac-key).                      |
| `--catalog-dir`           | required         | Directory of tenant catalogs.                                                                       |
| `--catalog-reload`        | 30 s             | Reload interval. SIGHUP also reloads.                                                               |
| `--redis-addr`            | none             | Redis `host:port`. Required with any other Redis option. Without Redis, restart discards in-memory state. |
| `--redis-cluster`         | off              | Use Redis Cluster. `--redis-addr` accepts one seed or a comma-separated list.                       |
| `--redis-user-file`       | none             | File holding an ACL username. Requires `--redis-password-file`.                                     |
| `--redis-password-file`   | none             | File holding a password or static AUTH token. Use alone for password-only AUTH.                     |
| `--redis-tls`             | off              | Turn on TLS with system roots.                                                                      |
| `--redis-tls-ca`          | none             | Turn on TLS and trust this PEM CA bundle instead of system roots.                                   |
| `--redis-tls-server-name` | dialed host      | Use this certificate name for all connections. TLS required.                                       |
| `--records-file`          | stdout           | Append JSONL decision records to this file.                                                         |
| `--timing-log`            | none             | Diagnostic timing TSV with attempt IDs only. For performance work.                                  |
| `--denied-pairs`          | none             | JSON list of denied directed provider pairs. Unset or empty denies no pair.                         |

## HMAC key

Use the same nonempty file for the adapter and sidecar. Each reader removes one trailing newline. For a new key, direct the output of `openssl rand -hex 32` to a private file.

Mount the file read-only. Do not put the key in an environment variable or log. The sidecar reads keys at startup. The adapter reads the file again when its inode, size or modification time changes. See [key rotation](operate.md#rotate-the-hmac-key).

## Redis

Connect all sidecars to database 0 on one dedicated Redis 7 or later deployment. Permit Lua scripts and client setup. For an ACL user, grant access to `rr:*`:

| Mode | Required commands |
| --- | --- |
| Both | `EVALSHA`, `HGETALL`, `TIME`, `PEXPIRETIME`, `HGET`, `HSET`, `HDEL`, `PEXPIRE`, `SET`, `PTTL` |
| Standalone | Also `SCRIPT LOAD` |
| Cluster | Also `EVAL` and `CLUSTER SHARDS` or `CLUSTER SLOTS`. All nodes must accept connections from the sidecar. |

Mount credentials read-only. The sidecar reads them at startup and removes one trailing newline. Never put passwords in arguments, URIs, environment variables or logs.

Use TLS 1.2 or later. Make sure that the certificate covers each host or the explicit server name. The client does not support client certificates or renewable IAM tokens.

| Deployment | Endpoint | Authentication and TLS |
| --- | --- | --- |
| Local fixture | `redis:6379` on the private network | No authentication or TLS. The [R1 overlay](../../experiments/perf/r1/compose.yaml) uses a test CA. |
| [GCP Memorystore](https://docs.cloud.google.com/memorystore/docs/redis/connect-redis-instance) | Write endpoint | For TLS, use the secure port and instance CA. For AUTH, use the password file alone. |
| [Memorystore Cluster](https://docs.cloud.google.com/memorystore/docs/cluster/connect-cluster-instance) | Discovery endpoint with `--redis-cluster` | For TLS, use the cluster CA. IAM is not supported. |
| [AWS ElastiCache](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/Endpoints.html) | Primary endpoint or configuration endpoint with `--redis-cluster` | Use provider DNS for TLS. Use a password file for AUTH. Add a username file for RBAC. |
| [AWS MemoryDB](https://docs.aws.amazon.com/memorydb/latest/devguide/nodes-connecting.html) | Cluster endpoint with `--redis-cluster` | Use TLS, provider DNS and both ACL files. |
| Redis or [Valkey](https://valkey.io/commands/pexpiretime/) | Write endpoint or cluster seeds | Use system roots or a private CA. |

Managed connections, certificate names and Valkey behavior are **NOT CHECKED**. See [Redis operations](operate.md#redis).

## Catalogs and aliases

Create one [catalog](../../deploy/compose/router/catalogs/tenant-a.json) per tenant. Use 1 to 128 ASCII letters, digits or characters from `._@/+-` for the tenant ID. Percent-encode the ID in the file name. For example, `org/team` becomes `org%2Fteam.json`.

| Key             | Example value                                        | Meaning                                                               |
| --------------- | ---------------------------------------------------- | --------------------------------------------------------------------- |
| `aliasDefaults` | `"router/auto": "route-small"`                       | Default model for unchanged requests.           |
| `models`        | `route-small` with `provider`, `domain`, `efforts`   | Targets. `efforts` maps a neutral level to JSON-pointer body changes. |
| `routes`        | `"medium": {"model": "route-big", "effort": "high"}` | The target for each tier.                                             |
| `fallbacks`     | `"route-small": ["route-big"]`                       | One fallback hop, on the same provider and domain.                    |
| `rollout`       | `{"state": "live", "engine": "table"}`               | What serves. See [Operate: rollout](operate.md#rollout).              |
| `classifier`    | not set in the example                               | The classifier clients and the active one.                            |

Use [contract §8](../contract.md#8-configuration) for all keys and defaults.

- Add each routed alias to `aliasDefaults`. Keep alias names distinct from every `gateway_model` name.
- Set `contextWindow` on each explicit target. A missing value prevents selection.
- For Auto, set [capability by effort and activity](capability.md). The sidecar logs missing values.
- For a model without a prompt cache, set `models.<alias>.cache.mode` to `disabled`.
- To change the baseline output estimate of 1024 tokens, set `policy.outputEstimateTokens`.
- To price unmeasured output by effort, set positive `models.<alias>.outputScale` values for configured efforts. Include `high` to scale the baseline; without both source and target scales, the estimate stays unscaled. Measured output for the same model and effort takes precedence. Do not redistribute private evidence.
- To limit ordinary Auto nominations, set `policy.effortCeiling` to an effort level such as `high`. It is unset by default. Failure escalation can nominate above it.

After [upgrading all sidecars](operate.md#upgrade-and-rollback), set `policy.adaptiveEconomics: true` in the base policy to opt in to [adaptive economics](../contract.md#10-auto-engine-details). It defaults to `false`. On ordinary new asks, scoped live Auto uses the lower median request count from the last five completed asks in the same phase and scope, or fewer if less history is available. An explicit `activityHorizonRequests` entry takes precedence. With no matching history or override, Auto uses `downgradeHorizonTurns`.

When no plan qualifies and the current credit model can meet demand at an eligible effort, switching to another credit model must also cover a cold return. The reserve affects selection only, not reported costs or the cash cap. A distinct request counts even if it fails. Retries do not count. These counts do not measure cache warmth or savings.

A model with `requiresOwnHistory: true` cannot share a catalog with another provider. The loader rejects unknown keys, duplicate aliases and fallbacks across providers or domains.

At a new ask, all provider pairs pass the pair filter by default. Other [move rules](../contract.md#10-auto-engine-details) still apply. To block one direction, put `[{"from":"provider-a","to":"provider-b"}]` in the `--denied-pairs` file. Use known provider names. Restart the sidecar after changes.

### Check alias defaults

A passthrough does not replace the requested model. The LiteLLM deployment behind that alias must match the tenant's
`aliasDefaults` target under [precondition 8](../contract.md#2-preconditions-on-the-gateway). Reuse the target's
`litellm_params` with a YAML anchor to keep them aligned. Share an alias only when every tenant that declares it names
the same target group. For different defaults, use distinct aliases such as `router/team-a/auto-balanced` and
`router/team-b/auto-balanced`. Update virtual key and team access for the new names. If the adapter sets
`routed_aliases`, update the list and restart the adapter workers to load it.

From the repository root, run this preflight on the final LiteLLM YAML and the complete catalog directory that the
sidecar will load. Run it before startup and before publishing a change to either input. A nonzero exit blocks the change.

```sh
uv run --no-project --with pyyaml==6.0.4 python -I tools/check-alias-defaults.py \
  --litellm-config /etc/litellm/config.yaml --catalog-dir /etc/router/catalogs
```

Use a static `model_list` with includes and model-name environment references resolved. If a deployment in a checked group
uses `supported_environments`, render its active deployments for the destination environment before running the check.
Use concrete provider models, not LiteLLM strategy routers. Do not change checked names through an alias map or a
team-specific deployment.

The check ignores blocked deployments and deployments excluded from Messages by endpoint enforcement. Put batch
and Messages deployments in separate groups. For eligible deployments, the check compares `litellm_params`,
the native Messages and Responses opt-ins, and `model_info.mode`, `base_model`, `deferred_tools` and
`default_reasoning_effort`. Provider-specific overrides must match. A named credential can supply settings from a
deployment or from the router's `default_litellm_params`.

The check ignores `api_key`, `order`, `weight`, `rpm`, `tpm`, `itpm`, `otpm`, `rpd`, `tpd`, `daily_reset_time`,
`cost_per_second`, `tiered_pricing`, and pricing keys with these prefixes: `input_cost_per_`, `output_cost_per_`,
`cache_creation_input_token_cost`, `cache_creation_input_audio_token_cost`, `cache_read_input_token_cost`,
`cache_read_input_audio_token_cost` and `explicit_cache_read_input_token_cost`.

The check does not inspect a running registry, key or team policy, or later deployment changes. Keep the checked model
list authoritative for routed aliases and target groups. This does not replace sidecar catalog validation.

### Local profiles

Both [profiles](providers.md) use Auto. The alias `router/auto` uses the catalog mode. For one request, select `router/auto-cost`, `router/auto-balanced` or `router/auto-quality`. For a fixed model, request its `gateway_model` directly.

The shipped `work` and `personal` catalogs use `claude-haiku-5-5` for all four aliases. Each proxy example reuses that target's `litellm_params` through `*baseline`, so the single-tenant examples need no change.

Neither profile includes tier pins. For `router/pin-<tier>`, add a deployment and an `aliasDefaults` entry. Update team and virtual key access together.

## Classifiers

Select one [approved client](../gates/G2.md) with `classifier.active`. Without an active client, ratings are unavailable. The catalog cannot add arbitrary endpoints or models.

| Client                            | Credential (environment variable)             | Default timeout |
| --------------------------------- | --------------------------------------------- | --------------- |
| `jev`                             | `TYPESAFE_API_KEY`                            | 1500 ms         |
| `clef`, `clef-flash`, `clef-omni` | `CLOUDFLARE_API_TOKEN`, account ID in the URL | 3000 ms         |
| `valar-joey`, `valar-elephant`    | Valar CLI sign-in, else `VALAR_API_KEY`       | 3000 ms         |
| `ollama`                          | none, loopback `http` only                    | 5000 ms         |

Pass the variable named by `key` only to the sidecar. Docker administrators can read Compose environment values. A client timeout does not extend the [route deadline](operate.md#route-deadline).

### Valar sign-in

The owner signs in with `valar login`. Set `VALAR_SSO_FILE` to the CLI file, normally `~/.valar/config.json`. Neither example mounts it by default. Mount the directory read-only so that file replacement stays visible:

```yaml
services:
  router-1:
    environment:
      VALAR_SSO_FILE: /run/valar/config.json
    volumes:
      - ${HOME}/.valar:/run/valar:ro
  router-2:
    environment:
      VALAR_SSO_FILE: /run/valar/config.json
    volumes:
      - ${HOME}/.valar:/run/valar:ro
```

The [reader](../../src/service/cmd/router/valarsso.go) rejects duplicate fields. It requires a nonempty suffix after `vlrsso_` in `api_key`. The field `sso_ended_at` must be absent or empty. The optional endpoint must be empty, `https://api.valarhq.ai` or its `/v1` path. A final slash is permitted.

The sidecar rereads a changed file without copying it or logging the token. If the login is invalid, the client uses `VALAR_API_KEY`. Without either credential, the rating is unavailable.

Keep the host file at mode `0600`. On macOS with Docker Desktop 29.5.2, user `65532:65532` read a synthetic file through the mount. On systems that retain host ownership, use `user: "${HOST_UID:?}:${HOST_GID:?}"` for both sidecars. Set these values from `id -u` and `id -g`. Linux behavior is **NOT CHECKED**.

### Ollama forwarder

Plain HTTP is permitted only on loopback. The [personal forwarder](../../deploy/personal/compose.example.yaml) shares the sidecar network namespace. It forwards `127.0.0.1:11434` to `host.docker.internal:11434`. The local fixture uses classifier stubs instead.

```json
{
  "api": "ollama",
  "endpoint": "http://127.0.0.1:11434/api/chat",
  "model": "qwen3.5:9b",
  "key": null,
  "timeoutMs": 5000
}
```

## Budgets and virtual keys

LiteLLM enforces budgets and records API list prices even for subscription traffic. See [key creation](install.md#create-a-virtual-key) and [profile costs](providers.md#costs-and-limits).

## Live override layout

Keep private files in `~/.config/litellm-model-router/` outside the repository. Use mode `0700` for the directory and `0600` for files. Never commit them. Do not use `docker compose config` without `--quiet`. It prints environment values.

See the [private file templates](../../deploy/personal/) and the [live setup](../../tests/integration/live/README.md#runbook).
