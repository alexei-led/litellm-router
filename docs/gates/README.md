# Release gates

The [contract](../contract.md) defines behavior. The [board](../team/board.md) records approvals, waivers and results. These criteria apply to phase acceptance. A release tag alone does not close a phase (D56).

## Prerequisites

| # | Gate | Pass |
| --- | --- | --- |
| G0  | [Preconditions 1 to 8](../contract.md#2-preconditions-on-the-gateway)                                 | [Local evidence](G0.md) per item. [G0.8 preflight](../guide/configure.md#check-alias-defaults) passes on the deployment inputs. Gateway owners sign production items 1 and 2 in 3.1 and 3.2. |
| G1 | Reviewed contract, [OpenAPI](../../api/openapi.yaml) and [§11 fixtures](../../api/fixtures/README.md) | Both ends load the fixtures in CI |
| G2 | Classifier egress: approved fields (the projection), masking, endpoint list, data-processing terms | [Security owner signs off](G2.md) |

D18 permitted Phase 1 after G1. Phase 2 requires both previous exits. D50 permits router development before Phase 2 closes, not production approval.

On 2026-12-05, D18 waived E7 and the Valar part of E5 for Phase 0. Both remain validation requirements, not catalog admission rules (D57). Get owner approval for the request budget before live tests.

- E5: Capture the Valar effort and thinking fields for each configured level. Record unsupported levels.
- E7: Use Claude with thinking, then GLM, then Claude on consecutive new asks. Both moves must succeed without a retry that disables thinking. Remove foreign thinking by ordinal. Preserve tool IDs in both directions. Record cache reads per request and shared signature domains.

## Go sidecar

All tests, parity vectors and shared fixtures must pass. Require clean `go vet` and `staticcheck` results.

| Measure | Limit |
| --- | --- |
| Line coverage per package: `policy`, `turn`, `state` | At least 85 % |
| Continuation p99 with the memory store in CI | Less than 2 ms |
| Redis `begin` p99 over 10 000 calls in Docker | Less than 3 ms |

For an explicit pin during a busy review lease, require the [D61a behavior](../contract.md#73-scripts). The pin must route and expire the lease without changing its attempt ID. The old callback must return stale.

## Phase 2: Gateway integration

Use the [integration suite](../../tests/integration/README.md) on the minimum and latest stable pins. Require three consecutive passes on the minimum pin without flaky cases. Report LiteLLM `main` separately. Its result does not block release.

| Scope | Required result |
| --- | --- |
| Sessions | Cover all activities, long tool and child loops, compaction, keywords, pins, modes, missing sessions and provider changes on new asks. |
| Provider body | Assert the final model, effort, thinking and history. Compare every supported primary level across eligible fallback deployments. List unsupported levels per target. |
| Decisions | Assert classifier call counts, records and final state. Failed or late attempts must not commit state. |
| Routing faults | Exercise slow or unavailable sidecar and classifier, Redis outage and adapter exceptions. Require unchanged alias bodies and `unverified_alias_passthrough` for routing faults. |
| Provider errors | Pass HTTP 400 through unchanged. For native fallback, attribute 529 to the failed hop and exhaustion to the first hop. |
| Stream and guardrails | Billing success alone cannot settle a stream. A proxy failure hook alone cannot report upstream failure on replacement. |
| Other controls | Cover denied models and lost outcomes. Keep Chat Completions and Responses unchanged. Exclude prompt text and raw metadata from all logs. |

The terminal signal and replacement outcome policy remain **NOT CHECKED** ([E11](../../experiments/spike/E11.md)). Require a [manual smoke test](../../tests/integration/live/README.md) for each real provider and a passing R1 result.

### Release gate R1: latency

Use two replicas, Redis with TLS, real authentication and budget lookups. Derive body sizes (p50 and p99) from recorded Claude Code sessions. Use 80 % continuations, 15 % new asks and 5 % reviews.

| Load | Duration | Where the limits apply |
| --- | --- | --- |
| 50 requests/s | 10 minutes | Local gate |
| 200 requests/s | 2 minutes | Deployment-like hardware, row 3.5. Report only on a shared developer VM (D40, 2026-12-12). |

| Measure                 | Limit (provisional)                  |
| ----------------------- | ------------------------------------ |
| Added p95, continuation | less than 10 ms                      |
| Added p95, review pass  | less than 15 ms (no classifier wait) |
| Added p95, new ask      | less than 350 ms                     |
| Adapter timeouts        | less than 0.1 %                      |
| Outcome queue drops     | 0 at 50 rps                          |

At 200 requests/s locally, track continuation p95 ≤ 30 ms and review p95 ≤ 35 ms. Track full decision coverage and zero breaker bypasses. The VM cannot separate CPU contention from adapter cost.

Count queue losses at both rates. For each matched outcome and next route, record queue residence, service arrival and time from next route arrival to settlement. [E11](../../experiments/spike/E11.md) measured loopback arrival only. See [R1 results](../validation/r1.md).

## Phase 3: Gateway changes and shadow

| Step | Task | Done when |
| --- | --- | --- |
| 3.1 | Ingress strips caller identity headers and sets trusted values | A forged header test on staging passes |
| 3.2 | Network policy: LiteLLM pods accept traffic only from `gateway` | A direct call from another pod fails |
| 3.3 | Gateway record keeps `requested_model` and records the served model beside it | Records show the requested alias and the served model |
| 3.4 | Document gateway architecture, API contract and shared alias publication changes | Gateway owners approve |
| 3.5 | Managed Redis (contract section 7), TLS, `volatile-lru`, alarms on memory and latency | Load test from a pod meets the Phase 1 script figure plus network |
| 3.6 | Sidecar image, pod spec, HMAC secret and rotation, record sink and LiteLLM image with the adapter | A staging pod passes the gateway smoke test |
| 3.7 | Catalog for the first tenant and the `router/auto` alias | The loader accepts it on staging |
| 3.8  | Production gateway preconditions 3–8 (contract section 2)                                                                                                 | Gateway owners sign off on each precondition before the first production activation, shadow or live |

Before a LiteLLM upgrade or callback change, use the candidate and gateway callbacks for integration tests. An [interface audit](../validation/litellm-range.md) is insufficient.

Select `shadow` explicitly. The default is `live` (D58). Volunteers use `router/auto` with local routing off. Record the proposed and served routes separately.

- Measure adapter and classifier latency (p50, p95), timeouts, holds, unknown costs and estimated costs against baseline.
- Count provider changes and prefix sizes.
- Replay ratings with alternative margins, horizons and thresholds for moves in a loop.
- Propose capability scores by tenant and model.
- Compare offline labels with ratings by `attempt_id` and call ID.

| Measure | Limit |
| --- | --- |
| Duration and volume | 14 days and at least 5000 requests |
| Production traffic | All applicable R1 limits |
| Decision records that match a served outcome | At least 99 % |
| Classifier timeout rate | Less than 1 % |

Production without these results requires a written owner waiver (D50).

## Phase 4: Paired evaluation, then live

Agree on provisional limits with gateway owners before evaluation. Compare at least 50 [fixed tasks](../../tests/eval/README.md) against the fixed default. Include cache writes in billed cost.

Start volunteer traffic in `live` with Table and the local router off. Track actual cost, pins and concrete model overrides.

| Measure | Provisional pass criterion |
| --- | --- |
| Paired task success | No more than 2 points less than the baseline |
| Billed cost | At least 15 % less than the baseline |
| Live incidents | The router causes no incidents in 14 days of live traffic. |
| Rollback | One successful staging test that changes the rollout state to `off` |

## Release v0.3.0 acceptance

- The manager accepts parity with the owner vision across configured providers, activities and modes (D57).
- The owner and manager complete an end-to-end live test on the work profile. Claude, Valar and Codex must each complete routed turns without protocol errors. Record the results.
- The owner approves the live request budget before the test.
