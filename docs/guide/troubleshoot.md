# Troubleshoot the router

HTTP 200 alone does not prove routing. Compare [worker counters](operate.md#adapter-counters) with [decision records](operate.md#records-and-logs).

## Alias stays on the default

| Proxy log | Meaning and action |
| --- | --- |
| `Unsupported LiteLLM version <version>; router decisions disabled (minimum: 1.109.0)` | The version is unknown or too old. [Upgrade LiteLLM](../validation/litellm-range.md). |
| `LiteLLM routing surface is unverified; router decisions disabled` | Examine the [required interfaces](../validation/litellm-range.md#required-routing-surface) and callback order. |
| `LiteLLM <version> is newer than the conformance pin <pin>; routing enabled` | Routing continues on an untested version. |
| `Router alias passthrough: <reason>` | See the [fault table](../architecture.md#fault-table). Each worker logs a reason once per 60 seconds at most. Counters include each fault. |

If no message explains the result, examine these items in order:

1. Make sure that the client requests a [routed alias](configure.md#adapter) on `/v1/messages`.
2. Examine the user ID, tenant and optional team in the virtual key.
3. If the key specifies a team, find the team in LiteLLM.
4. Make sure that the adapter loads first.
5. Make sure that the proxy and sidecar share loopback and the HMAC key.
6. Examine the [rollout state](operate.md#rollout). Both `off` and `shadow` keep the default.

## Startup and storage

| Symptom | Diagnosis and action |
| --- | --- |
| `router stopped` on stderr | Correct the named [flag or file](configure.md#router-sidecar). The listen host must be `127.0.0.1`. Restart the sidecar. |
| `/readyz` returns 503 | Make sure that the key is nonempty and at least one catalog is valid. Examine stderr for loader errors. |
| A catalog change has no effect | Examine the percent-encoded tenant file name and `router_catalog_reload_errors_total`. [Reload the catalog](operate.md#reload-catalogs). Removing a file requires a restart. |

## Redis is down

The sidecar returns `503 unavailable` for scoped requests. Readiness can still pass. The sidecar does not switch to memory.

1. From the sidecar namespace, connect to the write endpoint and each cluster node.
2. Examine the [ACL and credential files](configure.md#redis).
3. For TLS, examine certificate dates, host names and the CA bundle.
4. Restore Redis connectivity.

For an expired fixture CA, use `./scripts/init.sh --redis-tls` in `deploy/compose/`. Recreate Redis and the sidecars.

## LiteLLM cannot connect to Postgres

If startup reports a password error, compare the volume and `.env` dates. A new `.env` cannot change an existing database password. Restore the original file for that volume.

Do not use `docker compose down -v` on shared data. It deletes keys, teams and spend.

## Empty reply on the proxy port

Compare `PROXY_HOST` with the container interface that receives published traffic. If they differ, bind the proxy to all container interfaces. Publish only on host loopback. See the [personal example](../../deploy/personal/compose.example.yaml):

```yaml
services:
  litellm-1:
    environment:
      PROXY_HOST: 0.0.0.0
    ports:
      - 127.0.0.1:4000:4000
```

## Sidecar unreachable after a proxy restart

If `route_error` increases, compare the network namespaces of the proxy and sidecar. A sidecar, classifier stub or forwarder can retain the old namespace. From the affected Compose project, recreate the containers together:

```sh
docker compose up -d --force-recreate --wait
```

## Remote classifier fails with error

If Jev or Clef returns `error` without advice, look for `/etc/ssl/certs/ca-certificates.crt` in the sidecar image. If absent, rebuild with the current [Dockerfile](../../src/service/Dockerfile). Do not mount a host CA file. The exact initial transport errors in [L6](../validation/phase-2.md) are **NOT CHECKED**.

## Classifier advice arrives late

For a `deadline` result, find `scope_hash` and `attempt_id` in the decision record. In Redis key `rr:s:{<scope_hash>}`, read only `pend[attempt_id].r.tier` before expiry. A valid tier indicates late advice.

For earlier advice, use a faster classifier or preload the Ollama model. The [route deadline](operate.md#route-deadline) still applies.

## Breaker opens under burst

Compare `route_timeout`, `route_error` and `breaker_open` per worker. If errors increase after a restart, examine [network namespaces](#sidecar-unreachable-after-a-proxy-restart). Do not change [breaker limits](operate.md#breaker).

## Route calls time out under load

A busy worker can delay the event loop beyond 420 ms. Compare CPU use and timeouts per worker. If one worker saturates, try [two workers per replica](operate.md#workers-per-replica). The [R1 burst tests](../validation/r1.md) did not establish a production worker count.
