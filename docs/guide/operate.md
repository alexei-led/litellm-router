# Operate the router

## Health checks

From the replica network namespace, use `http://127.0.0.1:8787`:

| Endpoint | What a successful response means |
| --- | --- |
| `/healthz` | The sidecar can serve HTTP. |
| `/readyz` | The sidecar loaded a current HMAC key and at least one valid catalog. |
| `/metrics` | Prometheus can read sidecar metrics. |

Readiness does not cover Redis or the classifier. The container probe uses `/readyz`. The local LiteLLM probe opens TCP port 4000 on `PROXY_HOST`. LiteLLM health endpoints and production scraping are **NOT CHECKED**.

## Metrics

| Metric                                                                                    | Watch for                                                   |
| ----------------------------------------------------------------------------------------- | ----------------------------------------------------------- |
| `router_http_requests_total`                                                              | Request rate and status codes.                              |
| `router_http_route_duration_seconds`                                                      | Route latency. The server ceiling is 410 ms.                |
| `router_http_replay_rejections_total`                                                     | Reused or stale signatures.                                 |
| `router_http_unexpected_flow_errors_total`                                                | Flow errors that are not mapped to a reason. Expected: 0. |
| `router_catalog_reload_errors_total`                                                      | Invalid catalog files. The last good catalog stays active.  |
| `router_cost_unknown_total`                                                               | Decisions where a price was unknown.                        |
| `router_secondary_estimated_total`                                                        | Decisions with an estimated stay or move price, even if rejected. The other price can still be unknown. |
| `router_records_enqueued_total`, `_written_total`, `_dropped_total`, `_sink_errors_total` | Decision records lost before they reach the sink.           |

## Adapter counters

For each replica, add the [`Counters`](../../src/adapter/router_adapter.py) values from all LiteLLM workers. The [fixture harness](../../deploy/compose/litellm/harness.py) prints `conformance counters` before each snapshot. The adapter has no exporter. A production exporter is **NOT CHECKED**.

| Counter | What the adapter counted |
| --- | --- |
| `unverified_alias_passthrough` | The adapter passed the alias request through unchanged after a routing fault. |
| `route_timeout`, `route_error` | The route call timed out or failed for another reason. |
| `breaker_open` | The [breaker](#breaker) prevented a route call. |
| `unsupported_litellm_version` | An unknown LiteLLM version or one earlier than `1.109.0` prevented routing. |
| `unsupported_litellm_surface` | The routing interface or callback order failed the compatibility check. The adapter skipped routing. |
| `route_precondition_error` | An identity, team, model access or request projection check failed. This includes a request-specific router (`user_config`) without a team. |
| `guard_fault` | The reply guard raised an exception. |
| `apply_rejected`, `apply_fault` | The guard rejected the decision or the adapter failed to apply it. |
| `hook_error` | A callback raised an unexpected exception. |
| `success_outcome`, `failure_outcome` | The adapter queued a success or failure outcome. These counts do not show delivery. |
| `queue_dropped` | The full queue discarded the oldest pending outcome or attempt. |
| `queue_drain_timeout` | The drain timeout expired. This does not prove event loss. |
| `event_send_failure` | An event call failed or timed out. |

## Records and logs

The sidecar writes JSONL to stdout or `--records-file` and logs to stderr. Neither contains prompt text or credentials.

1. Match the `x-router-decision` response header to `decision_id` in the decision record.
2. Find the outcome record with the same `attempt_id`.
3. If the outcome includes `served`, compare it with `selected` in the decision. A fallback can change the deployment.

`pt: true` means the sidecar kept the request on its alias. In that case, `selected` is the catalog default, not a
model rewrite or proof of what served. New decision records omit `pt` for explicit selections. Older records do not
carry `pt` for either path.

`cost.estimated: true` means the sidecar used list prices without a stored cache observation for at least one arm. This can be the stay arm alone for a proposed Auto pin. For credit billing, missing required input or output prices make that arm unknown. A missing cache read price defaults to the input price. Plan billing has known zero incremental cost even without API prices. An unknown arm and an estimated arm can occur in the same decision.

For cost and context fit, both engines count assistant tool arguments and visible thinking before history edits (D71). Both the stay and move estimates include thinking that a provider change may strip. Older adapters and requests that omit thinking text can lead to underestimates. The adapter sends only the [counts](../contract.md#51-post-v1route), not the arguments or thinking text. Neither count goes to the classifier or decision records.

Use `logrotate` with `copytruncate` for `--records-file`. After a rename, the sidecar writes to the old file until restart.

## Redis

Set [`maxmemory-policy volatile-lru`](https://redis.io/docs/latest/develop/reference/eviction/) on each primary. Keep memory in reserve. The fixture sets no memory limit.

Set alarms for high memory use, more evictions and latency near 25 ms. Measure latency from the sidecar network. Compare scoped `503` responses with [adapter bypasses](troubleshoot.md#redis-is-down).

SIGHUP does not reload Redis credentials. Managed failover and rotation are **NOT CHECKED**.

| Change | Sequence |
| --- | --- |
| Password | Add the new password. Restart sidecars with the new file. Retire the old password. Without overlap, expect a routing bypass. |
| Private CA | Install a bundle with both CAs. Restart sidecars. Replace certificates on all nodes. After successful connections, remove the old CA. Restart sidecars again. |

## Rollout

The current implementation applies one state per tenant catalog. Per-group rollout as specified in [contract §8](../contract.md#8-configuration) is **NOT CHECKED**.

| `rollout.state` | Served route |
| --- | --- |
| `off` | Alias default. The reason is `no_scope`. |
| `shadow` | Alias default. The sidecar records the engine proposal. |
| `live` (default) | Engine selection if the adapter accepts it. |

Set `rollout.engine` to `table` (default) or `auto`. Without `rollout`, legacy `routingEngine` maps `table` and `auto` to live mode and `shadow` to shadow with Table. Remove conflicting legacy values.

Without a classifier, a live catalog logs `no complexity or activity routing, only keywords and pins`.

## Classifier startup

At startup, each sidecar selects the first active authenticated classifier in tenant-name order (D61b). It skips `off` catalogs and local Ollama. It sends one synthetic POST with no user data. The request uses `classifier.timeoutMs` without retries.

Readiness and routing do not wait for the request. It creates no routing record and does not affect the breaker. Later ratings can reuse the connection if the endpoint keeps it open.

On error, the sidecar logs `classifier startup warm-up failed` and continues. A catalog reload does not trigger another startup request.

The sidecar checks for idle classifier clients every 15 seconds. A client that has succeeded can receive a synthetic POST after at least one minute idle, if its configuration is still active and the last real rating was no more than 30 minutes ago. Startup and idle probes do not start or extend the 30-minute window. The next real ask after the window can be cold. Budget for up to 30 idle probes per active classifier client per replica after each period of real use.

Go's default HTTP transport closes idle connections after 90 seconds. Probes run concurrently, up to eight at a time. A busy sweep can delay later probes, and an upstream server or proxy can close a connection sooner. Ollama warm-up calls request `keep_alive: 2m` to keep the model loaded between probes. These requests do not change routing deadlines or affect the classifier breaker.

## Reload catalogs

Stage the edited catalog outside the watched directory. Run the [alias preflight](configure.md#check-alias-defaults)
with the proposed catalog set before moving the edited file into place. Wait for `--catalog-reload` (default 30 seconds) or send SIGHUP. Examine `router_catalog_reload_errors_total` and the next tenant decision.

An invalid or missing file leaves the last valid catalog active. To unload a removed tenant, restart the sidecar.

## Rotate the HMAC key

1. Write the new key to a separate file.
2. Restart each sidecar with `--key-file <new>` and `--previous-key-file <old>`.
3. Replace the adapter key by atomic rename.
4. Wait for all old receipts to expire. The local catalog sets `state.pendingTtl` to 10 minutes.
5. Restart each sidecar without `--previous-key-file`.

Full rotation on a running stack is **NOT CHECKED**.

## Route deadline

![The adapter waits 420 ms. The sidecar reserves time for state and the reply within its 410 ms limit.](../img/guide/route-deadline.svg)

A higher `classifier.deadlineMs` cannot extend the server limit. After successful settlement, an eligible continuation on the same lineage can use `late_rating`. Stateless calls cannot save advice. Streamed requests cannot settle on billing success alone. A stream can use earlier settled advice. See [state rules](../contract.md#73-scripts).

## Native stream confirmation

Stream settlement is off by default (D73). Billing can succeed after an SSE error or a disconnect. A `message_stop` alone cannot identify the serving deployment. See [E11](../../experiments/spike/E11.md#native-terminal-probe-pr-67) and [contract §4](../contract.md#4-adapter-hooks-litellm-v11090-and-later). Production confirmation is **NOT CHECKED**.

1. Before opting in, verify native Anthropic Messages on the exact gateway build, with its configured callbacks, every deployment in the group and every fallback path. Check that ingress forwards client disconnects to the proxy. Exclude translated protocols and paths where a guardrail or other callback can replace the response. Repeat verification after any of these changes.
2. Run the [mock probe](../../tests/integration/README.md#native-stream-probe) and check the target gateway separately. Verify that the iterator sees unchanged events through normal exhaustion and that the success log identifies the served group, deployment ID and API base on the same attempt. Check both a primary success and a recovered pre-open failure. Match the outcome and measured usage to the serving hop. Require no early success or success on an error, disconnect, malformed stream or missing signal.
3. Only after verification, list the exact served group names in the [adapter JSON](configure.md#adapter) under `stream_success_groups` and restart all adapter workers. Include a fallback group only if independently verified. To disable confirmation, remove the setting or set it to `[]` and restart the workers.

The adapter accepts either callback order. It declines confirmation if a frame exceeds 64 KiB, without changing what the client receives. Missing evidence leaves the pending entry to expire. Auto selection remains effective under [D69](../team/board.md); only a confirmed outcome can correct it to the served fallback and record measured usage. This option does not enable bounded wait.

## Breaker

![Five route errors in ten seconds open the breaker. After five seconds, one successful probe closes it.](../img/guide/breaker.svg)

While a worker skips sidecar calls, requests still go to the alias default. See [burst diagnosis](troubleshoot.md#breaker-opens-under-burst).

## Workers per replica

The [local launcher](../../deploy/compose/litellm/start.py) starts one worker per proxy. The [latency launcher](../../experiments/perf/r1/proxy.py) uses `R1_WORKERS`.

The local Mac comparison used 200 requests per second ([AD-98](../team/board.md)):

| Workers per replica | Result in the comparison |
| --- | --- |
| 1 | The process saturated at about 0.9 CPU core. Route calls timed out on 1.0 to 1.5 % of requests. |
| 2 | No route timeouts, breaker bypasses or queue losses in this interval. |
| 4 | A measured alternative to the two workers in the [R1 gate](../validation/r1.md). |

The production worker count is **NOT CHECKED**.

## Upgrade and rollback

For [adaptive economics](configure.md#catalogs-and-aliases) (D72), upgrade every sidecar before adding `policy.adaptiveEconomics` to a catalog. Older sidecars reject the key even when it is `false`. They also reject Redis records containing `auto.horizon`. No adapter change is required for this option.

To roll back D72, remove the key and stop all writers before restarting older sidecars. If the option was enabled, let affected scopes expire first (`state.scopeTtl`, default 4h after the last write). Disabling the option clears history at the next distinct request, not immediately in every scope.

For D69, drain and stop all old sidecars before new replicas serve live or shadow Auto traffic. Old sidecars reject Redis scope records that contain `pin.proposal`, `pend[attempt].auto_shadow` or `pend[attempt].auto_recovery` as unknown keys. The adapter then uses the alias default for affected requests.

For rollback, stop the new sidecars and let affected scopes expire (`state.scopeTtl`, default 4h since the last write). If you cannot wait, back up Redis and delete only the affected router scope keys before starting old replicas. Deletion loses all routing history for those scopes. Do not flush a shared database.

For D60, D70 and D71 input-size fields, upgrade **all sidecars before adapters**. For rollback, revert adapters first. Older sidecars reject unknown fields, including D70 `tool_result_chars` and D71 `tool_use_chars` and `thinking_chars`, with HTTP 400 `invalid_request`. The adapter then keeps the alias default.

D64 adds an `output` field to scoped Redis records. **Do not run old and new sidecars together.** Drain and stop all old sidecars for a gateway before any new sidecar serves. Upgrade sidecars before adapters. An old sidecar rejects a record with this field with HTTP 400 `invalid_request` (`src/service/internal/state/redis/store.go:138-140`, `src/service/internal/server/server.go:142-143`). The adapter passes the original request to the alias default on a non-200 route response (`RouterAdapter._post_route` and `RouterAdapter._pre_call` in `src/adapter/router_adapter.py`); the provider request can still fail for other reasons.

For rollback, revert adapters first and stop all new sidecars. Restore the prior tenant catalogs, or remove `outputScale` and `effortCeiling` from them. Before starting an old sidecar, remove the `output` field from every scope record, or leave routing on the alias default until the sliding `state.scopeTtl` has expired (default 4h). Verify that every intended tenant catalog loads after restart. Old sidecars reject the new catalog keys and the new Redis field.

The removal is irreversible: it deletes measured output samples, not the other scope fields. Back up the Redis database first. Use a maintenance identity with `SCAN`, `HEXISTS` and `HDEL` permissions for the scope keys; the ordinary runtime ACL may not grant these. Set `REDIS_HOST`, `REDIS_PORT` and `REDIS_DB` for the intended database. Add the deployment's approved TLS and authentication options. In Redis Cluster, use database 0 and repeat this procedure against each primary. Run these commands in Bash, with no sidecar writing scope records. First count affected records:

```bash
set -euo pipefail
scope_file=$(mktemp)
redis-cli -e -h "$REDIS_HOST" -p "$REDIS_PORT" -n "$REDIS_DB" --scan --pattern 'rr:s:{*}' > "$scope_file"
count=0
while IFS= read -r key; do
  present=$(redis-cli -e -h "$REDIS_HOST" -p "$REDIS_PORT" -n "$REDIS_DB" HEXISTS "$key" output)
  case "$present" in
    1) count=$((count + 1)) ;;
    0) ;;
    *) printf 'Unexpected HEXISTS response: %s\n' "$present" >&2; exit 1 ;;
  esac
done < "$scope_file"
printf 'Records with output: %s\n' "$count"
```

Check the database, primary, count and backup before removal. Then remove the field from the scanned keys:

```bash
while IFS= read -r key; do
  redis-cli -e -h "$REDIS_HOST" -p "$REDIS_PORT" -n "$REDIS_DB" HDEL "$key" output >/dev/null
done < "$scope_file"
rm "$scope_file"
```

Run the count block again on every primary. Continue only after every scan succeeds and every count is zero. Remove the new count file after checking it. If a command fails, stop and investigate before starting an old sidecar.

For D66 per-message effort, upgrade **all** sidecar replicas before upgrading adapters. The old sidecar
rejects the new `effort_beta_models` field. Enable `cache.effortScope: shared` for native Claude 5.5
only after all sidecars support D66. For rollback, revert adapters first and restore
`cache.effortScope: separate` for the affected models before deploying pre-D66 sidecars. Keep the new
sidecar readers until scopes with D66 state expire. The old Redis decoder rejects those scopes even after
adapter rollback. Active requests refresh `state.scopeTtl`; drain or retire the affected sessions and
wait for expiry before deploying old readers. Rolling back sooner leaves affected requests on the alias
default. Do not flush a shared Redis database.

D61a adds no Redis fields. During an upgrade, older sidecars can leave Auto leases or review advice without the Auto marker. The first `begin` on a new Auto sidecar can treat them as Table data and discard them.

| Unmarked data | How long it can affect routing |
| --- | --- |
| Lease alone | Until `lease.exp` |
| Staged advice | Until settlement or pending expiry |
| Settled advice | Until scope expiry |

After rollback, older sidecars apply their old observation rules to pending entries with ratings only. They can set `vote.m` for measured replies, write a missing pin and update dwell, provenance or cache. This lasts until settlement or `state.pendingTtl` expiry (default 10 minutes).

Do not switch affected scopes to Auto until their records expire. An older sidecar can miss the switch if Table advice settled before the first Table decision commit. The sliding `state.scopeTtl`, not `state.pendingTtl`, controls this case. See [contract §7.3](../contract.md#73-scripts).

## Restart and stop

SIGTERM and SIGINT stop new requests. The sidecar drains active requests and background tasks, then flushes records. In Compose, [recreate dependent containers](troubleshoot.md#sidecar-unreachable-after-a-proxy-restart) with the proxy. Keep the Postgres volume.
