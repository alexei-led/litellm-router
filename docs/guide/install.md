# Install

For a local test without a provider account, use the [Compose fixture](../../deploy/compose/README.md). Production enforcement is **NOT CHECKED**.

## What you install

![One LiteLLM replica shares a network namespace with the sidecar and optional Ollama forwarder. Redis and Postgres serve all replicas.](../img/guide/topology.svg)

Each worker loads [the adapter](../../src/adapter/router_adapter.py). It has its own breaker, counters and event queue. Workers share one [sidecar](../../src/service/cmd/router) at `127.0.0.1:8787`.

Use one host, one pod or a [shared Compose network namespace](../../deploy/compose/compose.yaml). All sidecars use the same Redis. LiteLLM stores keys, teams, budgets and spend in Postgres.

## Add the router to an existing proxy

Use LiteLLM 1.109.0 or later with the [required hooks](../validation/litellm-range.md). Before you enable routing, make sure that the proxy meets the [gateway requirements](../contract.md#2-preconditions-on-the-gateway).

### Build the sidecar

Use the Go version in [`src/service/go.mod`](../../src/service/go.mod).
From `src/service/`, build the sidecar:

```sh
go build -o router ./cmd/router
```

For containers, use [the Dockerfile](../../src/service/Dockerfile). The image includes the CA bundle for remote classifiers and a readiness probe.

### Install the adapter

The adapter requires LiteLLM, `httpx` and `packaging`. For each replica:

1. Put `src/adapter/router_adapter.py` on the Python import path or next to the LiteLLM configuration file.
2. Register the [callback and model groups](configure.md#litellm).
3. Create a matching [tenant catalog](configure.md#catalogs-and-aliases).
4. Mount the same [HMAC key](configure.md#hmac-key) read-only for both processes.
5. Set `ROUTER_ADAPTER_CONFIG` to the [adapter JSON file](configure.md#adapter) in each worker.

### Create a virtual key

Create a LiteLLM user. For a team key, create the team in Postgres and add the user. Give the team explicit access to the alias and each target. An empty team list or wildcard supplies no candidates.

Call `/key/generate` with your identifiers and model names. Without a team, omit `team_id`. Do not remap target names with key aliases. Keep the returned key private.

```json
{
  "team_id": "TEAM_ID",
  "user_id": "USER_ID",
  "metadata": { "tenant_id": "tenant-a" },
  "models": ["router/auto", "route-small", "route-big"],
  "allowed_routes": ["/v1/messages"]
}
```

See the [provisioning example](../../deploy/personal/provision-key.py) for budgets and route access.

### Start the sidecar and proxy

Before startup, include both startup and idle [classifier warm-up](operate.md#classifier-startup) in the approved request budget for each sidecar.

Start one sidecar per replica. This example uses a private test network. For other networks, configure [Redis authentication and TLS](configure.md#redis).

```sh
./router --key-file /run/secrets/router-hmac --catalog-dir /etc/router/catalogs --redis-addr redis:6379
```

Before you restart the proxy, review the [rollout state](operate.md#rollout). The default is `live`. After approval, restart the proxy.

### Send a request

Get owner approval for the request budget first. Real providers and classifiers can incur charges.

Set `PROXY_URL` to the proxy URL. Set `VIRTUAL_KEY` to the private key from `/key/generate`.

```sh
curl -i "$PROXY_URL/v1/messages" \
  -H "x-api-key: $VIRTUAL_KEY" \
  -H 'anthropic-version: 2023-06-01' \
  -H 'content-type: application/json' \
  -d '{"model":"router/auto","max_tokens":64,"messages":[{"role":"user","content":"Hello"}]}'
```

Find `x-router-decision` in the response headers. Match it to the [decision record](operate.md#records-and-logs). Compare the selected route with the served route. If they differ, see [Troubleshoot](troubleshoot.md#alias-stays-on-the-default).
