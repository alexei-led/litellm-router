# Contract v2: wire, adapter, state and configuration

Draft 1 (2026-12-02) defines v1 behavior for the Go sidecar and Python adapter. The header `x-router-contract: 2` identifies the wire version. The version changes only when the wire format changes.

LiteLLM references use `v1.109.0` unless specified. Phase 0 covers **(verify)** items. Phase 3 data determines final values for **provisional** items.

| Topic   | Sections                                                                                                                                                                                    |
| ------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Gateway | [Scope](#1-scope-of-v1) · [Preconditions](#2-preconditions-on-the-gateway) · [Identity](#3-identity-and-scope) · [Hooks](#4-adapter-hooks-litellm-v11090-and-later)                         |
| Sidecar | [OpenAPI](../api/openapi.yaml) · [Wire format](#5-wire-format) · [Fixtures](#11-fixtures)                                                                                                   |
| Routing | [Turn detection](#6-turn-detection-anthropic-messages) · [State](#7-state-in-redis) · [Configuration](#8-configuration) · [Reason codes](#9-reason-codes) · [Auto](#10-auto-engine-details) |

Change 2026-12-13 (board D57, owner vision): the router picks provider, model and effort for each turn from complexity, activity and mode, across every provider in the tenant catalog. Cross-provider moves at a new ask are allowed by default. E7 results are validation evidence, not admission (§§1, 3, 4, 6, 7.4, 8, 10, 11).

## 1. Scope of v1

| Item                   | v1                                                                                                                           |
| ---------------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| Protocol               | `anthropic-messages` (`/v1/messages`, `call_type` `anthropic_messages`) only                                                 |
| Chat Completions       | The adapter passes the request through unchanged.                                                                            |
| Responses              | Never routed in v1. A first request can create provider state that a later bypass cannot recover                             |
| Engines                | `table` and `auto`. Each tenant starts in the rollout state `live`. `shadow` and `off` are explicit operator choices         |
| Moves across providers | At a new ask only. Inside an open tool loop: same signature domain only, while the router holds the loop's state (section 3) |
| Fallbacks              | One hop, same provider and domain, same effort and thinking keys                                                             |
| Classifier clients     | One active client per tenant, from the G2-approved list in the catalog (`docs/gates/G2.md`).                                 |
| Not in v1              | Adapter route cache, `history.trim_tool_results`, moves across domains inside a loop, hold doubling |

## 2. Preconditions on the gateway

The router trusts identity only if all preconditions hold. Gate G0 checks the local stack.
Phase 3 checks production enforcement (plan steps 3.1, 3.2 and 3.8).
If any precondition is false, do not enable the router.

1. Identity in `UserAPIKeyAuth` comes from a LiteLLM virtual key or trusted custom authentication. If custom authentication reads identity headers, the ingress removes client copies and sets trusted values.
2. If custom authentication trusts identity headers, LiteLLM accepts traffic only from that ingress (for example, a network policy), and only the ingress holds any shared gateway key.
3. The callback list has `router_adapter` as the first configured application callback, before custom authentication callbacks and each guardrail callback. LiteLLM's built-in budget limiter runs ahead of configured callbacks (E9, v1.109.0), so the callback list alone does not place the adapter first.
4. Each routed alias model entry has a non-zero price. A zero-cost model skips all budget checks
   (`proxy/auth/auth_checks.py:1102-1113,1163-1168`).
5. No key or team sets `router_settings` for a routed alias group. The scheduler priority header is not used.
6. Router targets, including fallback targets, have no guardrail pipeline. Pipelines run before the callbacks (`proxy/utils.py:3196-3204`).
7. Set `custom_auth_run_common_checks: true` or independently verify equivalent alias admission before the adapter runs (E2, `proxy/auth/user_api_key_auth.py:3596-3601`). Target configuration is **NOT CHECKED** (E2).
8. Each deployment that can serve a routed Messages alias must serve its `aliasDefaults` target (§8, D68).
   Match its `litellm_params.model` and provider routing settings, including endpoint and model overrides, to a
   deployment that can serve Messages in the target `gateway_model` group. Include any named credential reference
   that can supply provider settings. A shared alias must name the same target group in every tenant catalog that
   declares it. Use distinct aliases when tenants need different targets. Run [G0.8](gates/G0.md) before enabling
   routing or changing either configuration. A passthrough reply still names no model.

## 3. Identity and scope

| Value       | Source                                                                  |
| ----------- | ----------------------------------------------------------------------- |
| `tenant`    | Key metadata or adapter default (see below)                             |
| `group`     | `UserAPIKeyAuth.team_id`, adapter `default_group`, or empty (see below) |
| `principal` | `UserAPIKeyAuth.user_id`                                                |
| `session`   | Header `X-Claude-Code-Session-Id` or LiteLLM fallback (see below)       |
| `child`     | Header `X-Claude-Code-Agent-Id` or LiteLLM fallback (see below)         |

![The scope hash joins five identity components in order.](img/scope-key.svg)

- The adapter reads `tenant_id` from `UserAPIKeyAuth.metadata`. If the field is absent, it uses its optional
  `default_tenant`. If neither is set, the adapter does not route. A present but invalid tenant does not use the default.
  The user is required: a missing or empty `user_id` stops routing. The hook then serves the request unchanged on the
  alias default and counts `unverified_alias_passthrough` (section 4). The team is optional (D42, D51).
- The adapter uses `team_id` as the scope group if it is present and not null. Only a missing or null `team_id`
  means no team; then the adapter uses `default_group` if set, or no group (D51).
- A team ID or `default_group` must be a string of 1 to 256 UTF-8 bytes without 0x1F. An invalid team ID,
  including an empty string, prevents routing and does not use the default. An invalid `default_group` fails
  adapter configuration load. `default_group` is a scope label only. Never pass it to LiteLLM authorization,
  the deployment registry, or budget checks.
- A non-empty Claude Code session or agent header keeps the existing behavior: missing session means no scope, and
  missing agent means `main`. The adapter does not add validation to these headers (D43).
- When both Claude Code headers are absent or empty, the adapter uses LiteLLM's resolved `data["litellm_session_id"]`
  as the session. It uses `litellm_metadata._complexity_router_child_session_id` as the child, or `main` if that field
  is absent, null, or empty. The parent header is not a child ID: siblings can share a parent. This uses LiteLLM
  a private child field (`proxy/litellm_pre_call_utils.py:218-245,1957-1975,2036-2045` at `v1.109.0`;
  `proxy/litellm_pre_call_utils.py:378-406,2283-2301,2361-2373` at `v1.113.4`; D43).
  A value from LiteLLM's `missing_session_id: generate` policy is not a session value. The policy uses a trace ID
  when available, or mints a UUID. It sets `litellm_session_id_generated` in the request metadata
  (`proxy/litellm_pre_call_utils.py:1120-1129` at `v1.109.0`). When that marker is set, treat the request as having
  no session value. The child is then `main`.
- Each selected LiteLLM fallback ID must be a string of 1 to 256 UTF-8 bytes and must not contain 0x1F. The child
  value `main` is reserved for the default: an explicit LiteLLM fallback child equal to `main` is invalid (D49).
  An invalid present fallback value means no scope (`no_scope`); the adapter does not try a lower-priority source
  or send the invalid value. These checks do not apply to Claude Code headers.
- Scope key: `SHA-256(tenant ‖ group ‖ principal ‖ session ‖ child)`, with `‖` a 0x1F separator. With no group,
  the group component is empty. A valid group is non-empty, so this value cannot collide with a group name.
- The service rejects a route call if `tenant`, `group`, `principal`, `session` or `child` contains 0x1F.
  It also rejects the call if `tenant` contains `:`. Both checks return `400 invalid_request`.
  These checks prevent two identities from sharing a scope key or hold key (AD-58).
- `session` and `child` are caller hints. A forged value changes only the caller's own scopes. The lineage check
  (section 7) stops a mismatch from committing state.
- A new scope or a lineage reset with an assistant message has no proof of continuity. On a new ask,
  exclude explicit targets with `requiresOwnHistory`, including targets whose fallback has it. All other targets
  follow section 10, including for cross-provider moves. Strip every thinking ordinal, even when the alias default
  serves instead. If the request has no assistant message, use the ordinary rules.
- A scoped continuation with no `run` anchor and no pin serves the alias default without a model or effort move.
  The reply strips every thinking ordinal and keeps thinking off as specified in §7.3. Treat the request as a new ask for rating and
  reason only. Keep thinking off for the recovered loop, including retries (§7.3). After scope expiry or eviction,
  the alias default may differ from the provider that wrote the history. Stripping protects signature compatibility,
  not history ownership. The history flag excludes explicit targets, not alias passthrough. Section 8 forbids mixing
  flagged models with another provider. The denied-pair list cannot check the unknown writer; for a new ask after
  state loss it checks the move from the alias default (section 10).
- No session (`no_scope`): a missing or invalid session value, including a Claude Code agent header with no session
  header. The service rates a new ask with no state and no pin. The route stays in the alias default's signature
  domain. The stateless gate (AD-81) excludes another group if the alias default, the candidate, or either group's
  fallback has `requiresOwnHistory`. A continuation keeps the alias default. Emit neither `strip_thinking` nor a
  `/thinking` removal for `no_scope`.
- With no LiteLLM team, the adapter resolves `allowed_models` from the key's model list (section 5.1), and the guard uses
  the key-level admission checks (section 4).

## 4. Adapter hooks (LiteLLM v1.109.0 and later)

LiteLLM `1.109.0` is the minimum release (D54). The adapter enables routing only when it recognizes the
required LiteLLM surface for the installed release and gateway: hook dispatch and order, request and auth
fields, registry and guard helpers, and deployment and logging fields. Select the guardrail replay path by
the available helpers, not the version number. The [compatibility audit](validation/litellm-range.md) lists
these dependencies, including private fields. The absence of an optional field on one request is not a
missing surface: follow that field's rule (for example, the child ID in section 3).

If the version is unknown or below the minimum, a required surface is missing, or the adapter cannot
verify the pre-call order, do not ask the sidecar for a route. Serve the alias default and warn once per
worker. This does not waive the client credential scope rule. If a newer stable release passes the surface
checks but is above the newest CI pin, enable routing and warn once per worker that conformance is not
verified on that release. A surface check is not a substitute for conformance before an operator upgrade.

`router_adapter.py` defines one `CustomLogger` subclass. Each hook is defined on that class, not inherited
(`proxy/utils.py:3265-3266,3599-3601`).

| Hook                                      | Signature                                                                         | Use                                                                    |
| ----------------------------------------- | --------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| `async_pre_call_hook`                     | `(self, user_api_key_dict, cache, data, call_type) -> dict`                       | Call `/v1/route`, guard, apply. Return the dict                        |
| `async_pre_call_deployment_hook`          | `(self, kwargs, call_type) -> dict or None`                                       | Enforce the serving deployment's client credential scope               |
| `async_post_call_failure_deployment_hook` | `(self, request_data, exception, call_type, fallback_depth)`                      | One failed attempt: `/v1/attempt`                                      |
| `async_post_call_streaming_iterator_hook` | `(self, user_api_key_dict, response, request_data)` | Observe native Messages terminal evidence without changing the stream (D73) |
| `async_log_success_event`                 | `(self, kwargs, response_obj, start_time, end_time)`                              | Terminal success: `/v1/outcome` (streamed completion must be verified) |
| `async_log_failure_event`                 | `(self, kwargs, response_obj, start_time, end_time)`                              | Diagnostics only; no `/v1/outcome`                                     |
| `async_post_call_failure_hook`            | `(self, request_data, original_exception, user_api_key_dict, traceback_str=None)` | Verified pre-open terminal failure: `/v1/outcome` (section 5.2)        |
| `async_post_call_response_headers_hook`   | (as in `custom_logger.py`)                                                        | Header `x-router-decision: <decision_id>`                              |

Rules:

- `async_pre_call_hook` acts only when `call_type == "anthropic_messages"` and `data["model"]` is a routed alias.
  The adapter's optional `routed_aliases` array lists them. When it is absent, every model whose name starts with
  `router/` is a routed alias. Any other request, including a model that is not a routed alias, returns `data`
  unchanged and calls nothing.
- For coverage checks, merge guardrails only on a candidate copy, not on the request returned by the hook.
  A rewrite keeps the alias request's guardrails (AD-92).
- Guardrail pipelines run before the pre-call callbacks at both tags (precondition 6). Sequential legacy
  callbacks run in list order. Parallel guardrails run after the sequential callbacks (`proxy/utils.py:3196-3204,
3239-3287,3317-3324` at `v1.109.0`; `proxy/utils.py:3870-3914`,
  `integrations/custom_logger_v2/planner.py:38-45,64-76`, and
  `integrations/custom_logger_v2/dispatcher.py:128-133,175-198,300-311` at `v1.113.4`). With the adapter first among
  configured application callbacks, its rewrite precedes configured legacy guardrails in both cases. Do not assume
  the same for an unverified callback plan. A `scan_raw_request` guardrail uses the snapshot taken before pipelines
  or pre-call callbacks, regardless of its position (`proxy/utils.py:3178-3194` at `v1.109.0`;
  `proxy/utils.py:3838-3854,3933-3957,4003-4017` at `v1.113.4`).
- Replay the installed router's deployment shaping for post-call coverage on the candidate copy. Use the
  legacy router defaults method when present (`router_python_core.py:5190-5209,5489` at `v1.109.0`).
  Otherwise use the recognized Rust router shaping path. Its defaults fill missing request metadata,
  except for the router's caching groups (`router_rust/invoke/shaping.py:425-442,814` at `v1.113.4`).
  If neither path can be verified, serve the alias default.
- The hook never raises. On any exception it returns `data` unchanged and counts `unverified_alias_passthrough`. The
  stock proxy turns an exception raised out of the hook into HTTP 500 (E10).
- "Unchanged" means: the request the provider receives is equal, as parsed JSON, to the same request with no adapter in
  the path (owner decision D14). Byte equality is not required: LiteLLM reorders and respaces JSON even with no adapter
  (E10). A checker parses both bodies.
- Success outcome fields come from `kwargs["standard_logging_object"]`: `model_group`, `model_id`, `api_base`,
  `completionStartTime`, `metadata.usage_object` (`types/utils.py:3432-3453,3871-3917`).
- For streamed success, use the served group from the success log, not `message_start.message.model`, which can name
  the requested alias. Do not settle the pin from billing success alone: a post-content SSE error can still log success.
  Require verified normal completion (`message_stop` without an SSE error). Do not replay onto a fallback after
  partial output. Without verification, send no terminal outcome and let the pending entry expire.
  The [E11 native terminal probe](../experiments/spike/E11.md#native-terminal-probe-pr-67) observed terminal SSE events in native Messages loopback.
  **NOT CHECKED:** the post-content terminal hook and its ordering in production
  (E11, `experiments/spike/E11.md:51,55-61,105`; `proxy/common_request_processing.py:3278-3287`,
  `router_python_core.py:7228-7253`, `llms/anthropic/messages/native/streaming_iterator.py:745-781`,
  `anthropic_passthrough_logging_handler.py:242-259`).
- LiteLLM, not the adapter, sets the client-visible status of a failed native Messages request. On a provider
  HTTP 529 that escapes the fallback walk before the response opens, `v1.109.0` responds with HTTP 500, while
  `v1.113.4` restores HTTP 529 (`litellm_core_utils/exception_mapping_utils.py:690-696` at `v1.109.0`;
  `proxy/anthropic_endpoints/answered_status.py:27-53, endpoints.py:247-254` at `v1.113.4`). The adapter
  still reports the mapped status to the sidecar (section 5.2).
- The headers hook runs once, when the stream opens (`common_request_processing.py:3147-3152`). The header carries
  the decision ID only. The served route goes in the outcome record.
- The adapter writes `requested_model`, `decision_id` and `attempt_id` under `spend_logs_metadata` in
  `litellm_metadata` (for `/v1/messages`, `litellm_pre_call_utils.py:374-381`). Spend logs keep only
  `SpendLogsMetadata` keys (`spend_tracking_utils.py:301-317`).

**Native stream confirmation (D73).** The optional adapter configuration
`stream_success_groups` is a list of nonempty gateway group names, empty by default.
Enable only for native Anthropic Messages groups whose complete deployment set, fallback path,
callback order and absence of response replacement have been verified on the target gateway.
Do not enable for translated protocols, unverified builds or groups that can replace streamed
responses. A group is not a provider inferred from a name or from the client-visible model.
Production verification remains **NOT CHECKED**. An empty list preserves the log-only behavior.

For a routed streamed attempt, join two observations in either order on the adapter's own
trusted attempt stamp, not on any client identifier:

1. The iterator completed normally after a native SSE `message_start` and a final
   `message_stop`. Match event names to the corresponding JSON `type`. An error event
   anywhere, malformed or incomplete framing, repeated or out-of-order boundaries, unexpected
   data after stop, cancellation, disconnect or iteration failure invalidates this evidence.
   Ignore SSE comments and ping events. Bound the parser's retained frame size and decline
   confirmation on overflow. Forward every chunk unchanged; never buffer the response or
   wait for the success log in the iterator.
2. The success log names a served `model_group` in the list and supplies the actual
   `model_id` and `api_base` (§5.2). Require nonempty values. Use the same usage, timing
   and redaction rules as for non-streaming success. Do not retain response content to join
   callbacks. Keep at most one candidate outcome per stamp and no global correlation table.

Only the second observation to arrive may enqueue a single `success` if both are valid and
the attempt is not terminal. Use the existing receipt, deduplication and sequence guards.
A pre-open failure or rejection wins if already terminal. Without both signals, leave the
attempt unconfirmed. Neither opening headers nor an iterator alone can prove served identity.
This does not enable bounded wait. See the native iterator hook chain in
`litellm/proxy/utils.py` (v1.109.0:4794–4815, v1.113.4:5555–5576) and detached billing in
`litellm/llms/anthropic/messages/native/streaming_iterator.py` (v1.109.0:763–779, v1.113.4:861–872).

### Client credential scope

Each router deployment declares `model_info.client_credential`: `anthropic` or `none`. An omitted value defaults to
`none`. Only a Claude deployment may declare `anthropic`. This value applies to the serving deployment, not its
provider protocol or model group.

Before each primary or fallback request leaves LiteLLM, the adapter enforces the serving deployment's value. For
`none`, it removes the client's `Authorization` header, the `oauth-2025-04-20` value from `anthropic-beta`,
the client's `x-api-key` header, and their corresponding LiteLLM copies, including `provider_specific_header` and a
client-derived `api_key`. LiteLLM can forward `x-api-key` when provider auth forwarding is enabled and that header
was not used for proxy authentication (`litellm_pre_call_utils.py:1554-1559,2695-2698`, v1.109.0). The adapter
preserves other beta values, deployment credentials, and `x-litellm-api-key`, the virtual key. For `anthropic`, the
client's Claude login may pass through. An unknown or unresolvable value must not allow the login to reach the
upstream. This rule also applies when the alias default is served after a rejection or adapter error; unchanged
passthrough above does not waive credential scope. Multiple credential profiles of one provider (for example, two
Codex subscriptions or work and personal Claude logins) use separate deployments or stacks; the router treats them as
catalog data.

The adapter enforces this rule in `async_pre_call_deployment_hook`, after LiteLLM sets `model_info` for the
selected deployment (`router_python_core.py:6810-6816,5424`; `utils.py:2331-2334`).

### Guard (in order; the first failure rejects the reply)

| #   | Check                                                                                                                                        | Source                                                                            |
| --- | -------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------- |
| 1   | `model` is a model group in the router, and `router_target: true` is in its `model_info`                                                     | `llm_router` model list                                                           |
| 2   | Caller can use it                                                                                                                            | `can_key_call_resolved_model` (`proxy/auth/auth_checks.py:5637`)                  |
| 3   | Per-model budget allows it (the team-member cap only with a LiteLLM team)                                                                    | `is_token_within_budget_for_model` (`proxy/auth/fallback_budget.py:117`)          |
| 4   | The target has no guardrail pipeline and meets the conditional `stream_options` rule below                                                   | Resolved target policy pipelines (E2); `model_deployments_support_stream_options` |
| 5   | Each `patch` op is on the path allowlist (section 5.3)                                                                                       | Adapter                                                                           |
| 6   | Each `history` op passes its precondition (§5.4). Each effort control passes its shape, placement, patch and primary checks (§5.3)           | Adapter                                                                           |
| 7   | Each `fallbacks` entry passes checks 1 to 4, and has the same provider and domain as `model` and supports any planned effort controls (§5.3) | Adapter                                                                           |

For check 2, when there is a LiteLLM team, the adapter loads the authoritative team object itself and checks the candidate against the team and applicable member access. A failed or unavailable team/member lookup rejects the reply and serves the alias default. Do not rely on the helper fallback: it catches team lookup errors and skips the member check (`proxy/auth/auth_checks.py:5660-5714`; E2, `experiments/spike/E2.md:32`).

Without a LiteLLM team, including when `default_group` is set, check 2 still calls `can_key_call_resolved_model`
for key, personal-key team grants, project and end-user access (`proxy/auth/auth_checks.py:5637-5658,5716-5765`,
v1.109.0). It also applies LiteLLM's standalone user model check (`can_user_call_model`) to each target when
there is a user record, as `common_checks` does for a direct request (`1323-1331,5975-6003`). Load the authoritative
user without upsert. A verified absent user adds no restriction; a lookup error rejects the reply
(`2990-3025,3087-3094,3129-3142`). Trusted auth without a LiteLLM user store must carry equivalent model restrictions
in the authenticated key's model list under precondition 7.

For check 3, when there is a LiteLLM team, the authenticated token must carry the authoritative effective team-member model cap. Any alternative admission under precondition 7 must populate it too. A failed cap lookup rejects the reply. A verified absence of a cap is not a failure (`proxy/auth/fallback_budget.py:159-176`). On the primary and each fallback, pass `team_member_model_budget_limiter=proxy_server.model_max_budget_limiter` to `is_token_within_budget_for_model` (`proxy/auth/fallback_budget.py:117-123,159-176`; `experiments/spike/e2-guard/run.py:156-161`).

Without a LiteLLM team there is no team-member cap. Check 3 still calls `is_token_within_budget_for_model`. The key budget is enforced. The user budget is also enforced for a key with no team (`fallback_budget.py:141-156`). The team-member branch needs a team ID and does not run (`159-176`). A failed key or user budget lookup still rejects.

For check 4, and for check 7 on each fallback, the adapter adds no guardrail (AD-92). It resolves every guardrail that LiteLLM would run if the request named the candidate group directly: all hook modes, deployment `model_info`, the policy engine, key/team/project metadata policies, request-selected policies, model-side compression, and each guardrail's own scope (stream, tags of each serving deployment, router metadata defaults). The candidate passes only if each of them, with the same effective settings, already runs on the alias request. A source the adapter cannot resolve rejects.

For check 4 and each fallback, require `stream_options` support if the request carries `stream_options` or LiteLLM would inject it for the streaming request. Reject the reply if any such target lacks support. Otherwise a target without support stays eligible; the adapter adds a `remove` op for `/stream_options`. The service does not send this op. The path is on the allowlist (section 5.3). LiteLLM's injection depends on settings, route type and alias support; it runs before the pre-call hook (`common_request_processing.py:608-639,2583-2596,2643-2648`, v1.109.0).

Without a LiteLLM team, use `team_id=None` for registry and stream capability checks; this does not grant access to team-owned deployments (`router_api.py:484-500`; `router_python_core.py:12408-12414`;
`litellm_core_utils/routing_common_utils.py:109-111`; `common_request_processing.py:590-603`, v1.109.0).

Team and team-member overall budgets are checked at auth for the request and do not depend on the model. Other
per-model caps (key `model_max_budget`, end-user, org) are not checked for the target. A group that sets them does
not get router targets (catalog check, and check 3 at runtime when the limiter reports a cap).

For an alias-default repair reply (`model: null`, no fallback), keep the requested alias and its admission. Checks 1–4 and 7 have no new target to check. For recovery, still verify the alias deployment keeps thinking off as required by §7.3; a failed verification is check 4. Apply checks 5 and 6 to the repair ops. The deployment hook still enforces client credential scope.

On a rejection, the adapter changes nothing (D14). This is a repair failure boundary: mandatory history and thinking repairs apply only to a reply that passes guard and apply. A rejected reply may leave incompatible thinking in the body. The same limit applies when no valid reply reaches apply (§5.1). It calls `/v1/outcome` with `kind: apply_rejected` and the check number.
It lets the request continue on the alias default.

### Apply (in order)

Apply using independent copies of every mutable subtree touched by the ops or metadata writes, including `messages`, `thinking`, `output_config`, `metadata` and `litellm_metadata`. Use a deep copy or copy-on-write, not a shallow outer copy. If guard or apply raises after a valid `200` reply, return the original `data` intact and count `unverified_alias_passthrough` (E10, `experiments/spike/E10.md:52,106-110`). Enqueue one terminal `/v1/outcome` with the held receipt, `kind: apply_rejected` and `reject_check: null`. Suppress any second terminal outcome for that decision. A successful apply keeps its normal provider outcome. Guard rejections without an exception still report their check number.

1. Run the `history` ops on `data["messages"]`.
2. Apply the `patch` ops, then the adapter's own `/stream_options` removal (check 4). Apply `effort_messages` with the request header in §5.3.
3. Set `data["model"]` and `data["fallbacks"]`.
4. Keep the alias request's guardrails and settings. The model-level guardrail merge runs only on the candidate copies used for checks 4 and 7.
5. Write the metadata keys.

### Deadlines and breaker

| Item                                 | Value (provisional)                                                              |
| ------------------------------------ | -------------------------------------------------------------------------------- |
| Adapter HTTP timeout for `/v1/route` | 420 ms (E10 re-run PASS locally, PR #13; confirm under deployment load)          |
| Service deadline for a reply         | 400 ms. The service answers before it, with a fallback decision                  |
| Classifier deadline on a new ask     | 300 ms                                                                           |
| Redis command timeout                | 25 ms                                                                            |
| Outcome and attempt calls            | Background queue in the adapter, 256 entries, timeout 1 s, drop oldest and count |
| Breaker                              | Open after 5 failures in 10 s. Half-open after 5 s. One probe                    |

## 5. Wire format

JSON over HTTP/1.1 on `127.0.0.1`. Content type `application/json`. Each request has headers:

- `x-router-contract: 2`
- `x-router-ts: <unix ms>`
- `x-router-sig: hex(HMAC-SHA256(key, ts ‖ "\n" ‖ method ‖ "\n" ‖ path ‖ "\n" ‖ body))`

The service refuses a signature older than 30 s or more than 30 s in the future. It also refuses a reused `(ts, sig)` pair in
that window. The key comes from a Kubernetes secret that both containers of the pod mount. Rotation: the service
accepts the current and the previous key.

Integer fields accept only JSON integer literals in the field's type range.
Decimal and exponent spellings, such as `1024.0` and `1e3`, return `400 invalid_request`.
Values outside the field's type range also return `400 invalid_request`.

All three endpoints return errors as `{"error":"<code>"}`. Apply these checks in order and return the first error:

1. Body size: above 8 MiB for `/v1/route` or 64 KiB for the other endpoints → `413 too_large`, before parsing.
2. Contract version: missing or not `2` → `409 contract_version`.
3. Timestamp, request signature and replay: any failure → `401 bad_signature`.
4. JSON syntax and request shape: any failure → `400 invalid_request`. Then verify event receipts (§7.5).
5. Service unavailable → `503 unavailable`.

![The request lifecycle connects route selection, provider calls and event reporting.](img/request-lifecycle.svg)

### 5.1 `POST /v1/route`

| Field             | Type                   | Rule                                                                                                                        |
| ----------------- | ---------------------- | --------------------------------------------------------------------------------------------------------------------------- |
| `attempt_id`      | string, UUIDv7         | Made by the adapter for each `async_pre_call_hook` call                                                                     |
| `call_id`         | string or null         | `litellm_call_id`. Correlation only                                                                                         |
| `protocol`        | `"anthropic-messages"` | v1 value                                                                                                                    |
| `requested_model` | string                 | A routed alias, for example `router/auto` or `gateway/auto` (section 4). Non-empty, no spaces                                   |
| `identity`        | object                 | `tenant`, `group`, `principal`, `session`, `child` (section 3). Empty `group`: no team or default. Null `session`: no scope |
| `allowed_models`  | array of strings       | The admitting model list (below)                                                                                            |
| `request`         | object                 | Projection (below)                                                                                                          |

`allowed_models` is the team's model list when `team_id` is present, from `get_team_object` (cached 60 s). Without a
LiteLLM team, it is the router model group names that the key may call. The adapter resolves the key's `models` list,
including `all-team-models` (unrestricted for a key with no team) and wildcard patterns, against the router's groups
(`proxy/auth/auth_checks.py:5266-5280,4877-4935`, v1.109.0). An absent or unrestricted key list admits every router
group.

Projection of an Anthropic Messages body. Anything not listed is not sent.
Before sending the projection, encode an integral float `max_tokens` (for example `1024.0`) as an integer literal.
Leave a non-integral value unchanged. The service rejects it, and the adapter passes the request through unchanged.

| Path                                               | Content                                                                                                                                                                                                                                                                                                                                                    |
| -------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `system`                                           | Text blocks only, each clipped to 4000 characters (head 2000, tail 2000)                                                                                                                                                                                                                                                                                   |
| `messages[].role`                                  | As sent                                                                                                                                                                                                                                                                                                                                                    |
| `messages[].content[]`                             | Blocks: `text` (full text), `image` (type only), `tool_use` (`id`, `name`, `act`), `tool_result` (`tool_use_id`, `is_error`, text, clipped to 8000 code points), `thinking` and `redacted_thinking` (`type` and `signature_sha256` only)                                                                                                                   |
| `tools[].name`                                     | Names only                                                                                                                                                                                                                                                                                                                                                 |
| `tools_chars`, `system_chars`, `tool_result_chars` | Optional non-negative integer code point counts, at most 2147483647. `tools_chars` counts the compact JSON serialization of the original `tools` array, with non-ASCII characters unescaped; `system_chars` counts the full text of all system blocks before clipping; `tool_result_chars` counts the normalized text of all tool results before clipping. |
| `tool_use_chars`, `thinking_chars` | Optional code point counts in the same range, before history ops (D71). |
| `thinking`, `output_config`                        | As sent                                                                                                                                                                                                                                                                                                                                                    |
| `max_tokens`                                       | As sent, except for integral float conversion                                                                                                                                                                                                                                                                                                              |

For assistant messages, sum the lengths of the compact JSON serializations of the individual
`tool_use.input` objects in `tool_use_chars`. Use the same serialization as `tools_chars`, including
braces but no enclosing array. Count an empty object as two code points. Ignore missing or non-object
inputs for this count; do not change how the adapter handles the block. Sum the lengths of string
`thinking.thinking` values in `thinking_chars`. Do not count signatures, redacted data or omitted text.
Omit each field when there was no corresponding object or string. A reported zero is valid.
These totals are for pricing and context fit only. Do not include them in lineage, history,
fingerprints, classifier input or decision records. Do not send the underlying values to the sidecar.

For each `tool_use`, the adapter derives `act` (`read`, `code`, `docs`, `ops`, or `other`). It uses the tool name
and, locally, the edit path or command. As in `claude-model-router`, an edit to a documentation path is `docs`.
Other file edits are `code`. Read-only commands are `read`. Shell writes, checks and operational commands are `ops`.
A tool other than the case-sensitive `Edit`, `Write`, `MultiEdit`, `NotebookEdit`, or `Bash` maps to `read`.
Use `other` only when classification inputs are unavailable. Go uses the bucket and does not reclassify
inputs. The projection does not copy raw paths, commands or other tool arguments from those blocks. G2 reviews this field and its egress
(`lib/facts.mjs:156-157,194-217,250-252`; `hooks/native-router.mjs:3958-3965`).

Normalize string message content to one `text` block. For a `tool_result`, default a missing `is_error` to false.
Keep string tool-result content as text. For a block array, join text blocks in input order with `\n` and drop
non-text blocks. An array with no text gives an empty string. Image-only and mixed tool-result inputs in LiteLLM
v1.109.0 are **NOT CHECKED** (`types/llms/anthropic.py:351-367` describes the shape; the provider path was not run).
Malformed content types fail with `400 invalid_request`.
Count the code points in each normalized tool-result text, including joining newlines, before clipping. Sum them in
`tool_result_chars`. This count is not part of lineage, history, classifier input or egress text.
After normalization, tool result text over 8000 code points keeps the first 4000 and the last 4000. `signature_sha256` is the lowercase
hex SHA-256 of the signature bytes. For a `redacted_thinking` block with `data` and no `signature`, hash the
`data` bytes into the same field.

The adapter never sends `secret_fields`, `metadata`, headers or `litellm_metadata`.
The optional `effort_beta_models` list names LiteLLM groups whose deployments pass the request-specific checks in §5.3.
It is not part of the transcript, lineage, or classifier input.

Reply `200`:

| Field             | Type                                 | Rule                                                          |
| ----------------- | ------------------------------------ | ------------------------------------------------------------- |
| `decision_id`     | string, UUIDv7                       |                                                               |
| `model`           | string or null                       | null: no change                                               |
| `patch`           | array of ops                         | Section 5.3                                                   |
| `history`         | array of ops                         | Section 5.4                                                   |
| `effort_messages` | optional array of `{before, effort}` | Native effort controls (section 5.3)                          |
| `fallbacks`       | array of `{model}`                   | At most 1 entry in v1                                         |
| `receipt`         | string                               | Opaque. The adapter sends it back on each outcome and attempt |
| `reason`          | string                               | Section 9                                                     |

When the sidecar emits a JSONL decision record, it sets `pt: true` if the reply has `model: null`. In that record,
`selected` is the catalog default, not a model rewrite or a measured outcome. Omit `pt` for a reply that names a model,
even if it names the default. `pt` is not a reply field. Use the outcome record's `served` field to identify the deployment when that field is not null.

For a request with a scope, Redis unavailable or a Redis command error returns `503 unavailable` (E10, `experiments/spike/E10.md:30,110`; AD-3). No scope remains a stateless `no_scope` rating.

On any error or timeout of `/v1/route`, and on any exception in the hook, the adapter passes the request on unchanged and
counts `unverified_alias_passthrough`. A provider's own response, including its 400, is not counted.

### 5.2 `POST /v1/outcome` and `POST /v1/attempt`

Outcome, at most one terminal event for each `attempt_id` (see the streamed completion rule in section 4):

| Field                   | Type                                                                                 |
| ----------------------- | ------------------------------------------------------------------------------------ |
| `receipt`               | string                                                                               |
| `kind`                  | `success`, `failure` or `apply_rejected`                                             |
| `served`                | `{model_group, model_id, api_base}` or null                                          |
| `status`, `error_class` | int, string or null                                                                  |
| `usage`                 | `input`, `output`, `cache_read`, `cache_write` (ints) or null                        |
| `ttft_ms`               | int or null (`completionStartTime − start_time`)                                     |
| `output_fingerprint`    | string or null (section 7.4)                                                         |
| `reject_check`          | int or null; null for a guard or apply exception, check number for a guard rejection |

Attempt, one for each failed deployment attempt (`async_post_call_failure_deployment_hook`):
All fields are required:

| Field                                | Type            |
| ------------------------------------ | --------------- |
| `receipt`, `model_group`, `model_id` | string          |
| `fallback_depth`                     | null or 1       |
| `status`                             | integer or null |
| `error_class`                        | string or null  |

For the primary, `fallback_depth` is null. For the fallback hop, it is 1 (E3, E9). Two failures in one fallback chain share an
`attempt_id`. Send `/v1/attempt` only from the deployment failure hook. Failed hops do not settle the request
(E11, `experiments/spike/E11.md:42-49,101`; `utils.py:1868-1880,2431-2443`).

For native Anthropic Messages HTTP errors before the response opens, `status` remains the mapped LiteLLM status,
not the status LiteLLM renders to the client (section 4). For classification, read the immediate provider
`BaseLLMException` in `exception.__context__` when `status_code_is_synthesized` is false. If the installed
LiteLLM instead exposes a verified provider-origin status, use it as the raw status
(`litellm_core_utils/exception_mapping_utils.py:2910-2927` at `v1.113.4`). Select that path by the available
surface. The origin stamp must agree with the recognized upstream HTTP error; a stamp alone is not proof.
Classify raw 529 as `overload`, 429 as `rate_limit`, and 500 as `server`. If the raw status is absent, synthesized,
unverified, or not one of those three values, use the mapped status:

- 429 → `rate_limit`
- 5xx → `server`
- 404 → `not_found`
- 401 → `authentication`
- 403 → `permission_denied`
- 400 → `invalid_request`

Authentication, permission denied and invalid
request do not set holds. Do not infer overload from mapped 500 or free text. **NOT CHECKED** by E11: other raw
statuses, providers and translated Messages (`experiments/spike/E11.md:113`; `exception_mapping_utils.py:651-696`). The log hook can
read the same context from `kwargs["exception"]` for diagnostics. Do not send exceptions or their headers to the service
(E11, `experiments/spike/E11.md:29-38,90-91,99`; `exception_mapping_utils.py:627-632,684-696`, `utils.py:138-158`,
`litellm_logging.py:4520-4553,4844-4860`).

Only an adapter-stamped routed attempt can send a failure outcome from `async_post_call_failure_hook`.
Send `/v1/outcome` with `kind: failure` only if a verified native upstream HTTP error escapes request processing before the response opens.
The error's provider must match the LiteLLM provider of the serving deployment identified by the router-stamped
`failed_deployment_id` on the exception (D42, LiteLLM `v1.109.0`, `router_python_core.py:5146-5173,6877-6880`).
Do not send a failure outcome when the upstream HTTP error, deployment, or provider cannot be verified.
Return `None`.
On fallback exhaustion, take both fields from the first hop's exception (`original_exception` in the proxy hook).
For B:529 → C:500, the outcome is `500` / `overload`. C reports `500` / `server` only on its own attempt.
Never emit an outcome from `async_log_failure_event`. It also fires on a hop that fallback recovers. The proxy hook
also runs for `ModifyResponseException`, which can return a guardrail replacement with HTTP 200. Guardrail replacement
outcome policy is unspecified (**NOT CHECKED**) (E11, `experiments/spike/E11.md:42-51,101,113`;
`proxy/anthropic_endpoints/endpoints.py:225-249,265-306`, `proxy/utils.py:4081-4088`, `router_python_core.py:9342-9356`).

Both reply `204`. Deduplicate attempts by (`attempt_id`, `model_id`, `fallback_depth`). Treat null primary depth
as a key value. Deduplicate terminal outcomes by `attempt_id` alone. A duplicate is accepted and ignored
(E11, `experiments/spike/E11.md:42-49`; `router_utils/fallback_event_handlers.py:877-886`).

### 5.3 Patch ops

`{op: "set" | "remove", path: <JSON Pointer>, value?: <json>}`. `set` requires `value` (explicit null is allowed
where the path permits it). `remove` forbids `value`. Reject an invalid shape before any edit.
Allowlist for `anthropic-messages`:
`/thinking`, `/thinking/type`, `/thinking/budget_tokens`, `/output_config/effort`, `/stream_options`. Values come from the catalog
`efforts` map of the target model. `/stream_options` allows `remove` only. The adapter adds it for a target without `stream_options` support (section 4, guard check 4). A `remove` that leaves `output_config` or `thinking` empty removes that parent (E5, `experiments/spike/E5.md:65-71`; AD-1). Live provider acceptance of `{}` is **NOT CHECKED** in E5.

**Per-message effort (D66).** For scoped live routes, use this form for native Anthropic Claude Opus 5.5,
Sonnet 5.5 and Haiku 5.5 with adaptive thinking (explicit or the model default). The catalog opts in with
`cache.effortScope: shared` and must map each configured level to the same native effort. The adapter verifies
all deployments in the selected group and the one-hop fallback, if any. Direct Anthropic API deployments
qualify; a custom endpoint must set `model_info.router_effort_beta: true` after the operator verifies that
it forwards both the system message and the documented beta. Request or router-default endpoint overrides,
opaque named credentials, existing per-message `output_config`, a `reasoning_effort` alias, deployment
`model_info.reasoning_effort_levels` overrides, and explicit non-adaptive thinking disable the beta.
If injecting the beta header would replace configured LiteLLM headers, keep the ordinary patch instead.
Caller-supplied top-level `output_config.effort` does not disable the beta. The thinking patch, if any,
must be the same across the model's efforts: `/thinking/type: adaptive` or `/thinking` with adaptive
thinking and optional `display: omitted` or `display: summarized`. Stateless requests and recovery
keep their existing patch behavior.

An `effort_messages` reply replaces the effort patch, not the rest of `output_config`. Leave the caller's top-level
`output_config.effort` unchanged. For each `{before, effort}`, insert `{"role":"system","content":[],"output_config":{"effort":effort}}`
before that zero-based ordinal in the **original** `messages` array (`before == count` appends). Keep every
previous control at its original offset. Offsets must strictly increase and be between 1 and `count`, and
must directly follow a user turn with new input, before its trailing system messages, if any. After validation, merge
`mid-conversation-output-config-2026-07-01` into the outgoing `anthropic-beta` header. A control that fails
its shape, placement, patch or primary eligibility checks rejects the whole reply (check 6). A fallback
that cannot use the beta rejects it at check 7.

Stage a new control only after new user input and only when no control applies yet or the effort changes.
A tool-result-only request replays the previous controls without adding one only if its active user turn
used the beta. The provider does not apply a new effort to a tool-result-only turn. Keep the previous
effort if it passes the eligibility checks for every serving target. Stage the actual serving pair and
do not acknowledge a deferred Auto proposal. If the active turn or target cannot replay, keep the ordinary
patch. Preserve the replay on retry. Cache preservation is not guaranteed across non-beta requests,
lineage reset, state loss or if a saved offset no longer matches its anchor.

See Anthropic [Per-message effort: Change the effort level and Errors](https://platform.claude.com/docs/en/build-with-claude/effort-per-message#change-the-effort-level)
and [System message placement limitations](https://platform.claude.com/docs/en/build-with-claude/mid-conversation-system-messages#limitations).
Sending a per-message `output_config` without the beta, using it on an unsupported model, or changing it with
Sonnet 5.5 `between_tools` or Haiku 5.5 `disabled` thinking returns 400. Per-message effort preserves the
existing prefix when the other cache inputs stay fixed; it does not share cache across models.

### 5.4 History ops

| Op               | Arguments            | Precondition checked by the adapter                                                                                      |
| ---------------- | -------------------- | ------------------------------------------------------------------------------------------------------------------------ |
| `strip_thinking` | `ordinals: [int]`    | Each ordinal is an assistant message. Removes its `thinking` and `redacted_thinking` blocks only. Tool use and text stay |
| `strip_keyword`  | `ordinal`, `keyword` | The ordinal is the last user message, its first text block starts with the keyword followed by a space or the end        |

`strip_keyword` removes the keyword and exactly one following ASCII space, if present. Detection and
stripping both require ASCII space or end of text after the keyword. Unlike the old parser, punctuation is not a boundary.
`nothink` selects the lowest tier and uses that tier's configured effort. It does not independently change effort (`claude-model-router` `lib/keywords.mjs:8-45`).

Only the adapter changes the body. A precondition failure rejects the whole reply (check 6).

## 6. Turn detection (`anthropic-messages`)

For turn detection, keyword detection and classifier input, the last message is the final message after dropping trailing `system` messages (D59). A `system` message earlier in the array stays in history. If no messages remain, there is no last message. Keyword stripping still uses the original message ordinal. This does not change lineage, which uses the full incoming projection.

| Point        | Rule                                                                                                                                                                                                                           |
| ------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| New ask      | The last message is `user`, and it has a text block that is not a harness block (below), and no `tool_result` block                                                                                                            |
| Continuation | The last message is `user`, and all its blocks are `tool_result` or harness blocks                                                                                                                                             |
| Spawn        | `child != main` and the scope has no record. Rate as a new ask using the final user message's text (below).                                                                                                                    |
| Review pass  | A continuation when reviews are enabled and either `n % reviewEveryRequests == 0` or a review was deferred (section 7.3)                                                                                                       |
| Escalation   | Table: a continuation with a repeated failure (section 6.1) different from the last consumed and last seen failures. Auto: evaluate a fresh signature/index only at a new ask or when consuming a review answer (section 7.3). |

Classifier advice is an object. `tier` is `micro`, `low`, `medium`, `high`, or `uncertain`.
`act` (activity) is `code`, `debug`, `explore`, `plan`, `review`, `ops`, `docs`, or `uncertain`.
`conf` (confidence) is a number in `[0, 1]`. These fields and `p` are required. Invalid advice uses
classifier-unavailable handling. The enum follows `claude-model-router` (`lib/config.mjs:6-10`).
Reject invalid advice rather than clamp it (`lib/classifier-apis.mjs:24-26,104-120`). `uncertain` is valid advice, not a malformed or unavailable reply.

The `p` object carries tier probabilities keyed by `micro`, `low`, `medium`, `high`, and `uncertain`. Each
value is in `[0, 1]` and the values sum to one (absolute tolerance `1e-12`). Optional `continuation` is
a probability in `[0, 1]` or null. Missing or null continuation probability contributes zero to `sameTaskOf`
(`claude-model-router` `lib/classifier-apis.mjs:159-181`, `lib/policy.mjs:10-12,185-193`). Advice can also carry `phase`:
`{"choice": phase, "p": probability}` or null. `phase` is `produce`, `reason`, `verify`, `execute`, `report`, or
`uncertain`. A phase other than `uncertain` is accepted at `p >= activityMass` (`lib/activity.mjs:17-20`). Both engines adjust the accepted activity by the accepted phase: `verify` or `execute` gives `ops`, `ops` with `reason` gives `debug`, and `ops` with `produce` gives `code`.

Classifier request (G2, [`docs/gates/G2.md`](gates/G2.md)). The service sends only these texts:

- `currentRequest`: the text blocks of the last message if it is a `user` message, else empty. A tool-result-only
  continuation (a review pass) gives empty text.
- `recentDialogue`: the text blocks of the earlier `user` and `assistant` messages, the last `classifier.recentTurns` of them.
- For Auto activity routing only: the goal and current-step text.

Prepare each text in this order. (1) Drop harness blocks and remove every `<system-reminder>…</system-reminder>` span anywhere
in the text (reference `lib/facts.mjs:5,146`). (2) Mask the whole text: replace each secret-shaped substring with `[secret]`.
Masked substrings are bearer and API-key tokens, AWS-style access keys, PEM private-key blocks, and the value of a
`password`, `secret`, `token` or `api_key` assignment. A PEM block with no `END` line is masked to the end of the text. (3) Clip
to `classifier.maxTextChars` characters, head and tail (reference `lib/facts.mjs:114-121`). Masking runs before clipping, so a
clip cannot split a secret past the mask.

The request also carries the catalog's tier routes. It carries no structured field other than these texts. That excludes the
system prompt, tool names, `act`, tool inputs and results, images, thinking blocks, identity, `allowed_models`, receipts and
headers. Text a person writes in prose (a path, a name, a tool name) goes out as written within these bounds. Only the mask
applies to it. The endpoint, protocol, model and key name come from the catalog entry of the tenant's active client, never
from a request. One call makes at most two attempts within its timeout, and retries only on 408, 429 and 5xx (reference
`lib/classifier-client.mjs:88`, `lib/classifier-contract.mjs:137`).

Harness blocks: text that starts with `<system-reminder>`, `<command-name>`, `<local-command-stdout>`, or a
compaction summary marker. The list is data in the catalog (`turn.harnessPrefixes`), from the gateway design and `claude-model-router`.

For a spawn, take the final message only if it is `user`. Drop harness and non-text blocks.
Join the remaining text in order with `\n`. Pass that string as the new ask. Missing content or a joined string with no
non-whitespace text uses classifier-unavailable handling. The reply reason is `new_ask` unless an applicable
precedence rule overrides it (§9). Unlike the old router, the gateway has no separate child description or prompt (`claude-model-router` `hooks/native-router.mjs:3057-3074`).

Lineage: `count` = number of messages. `prefix_hash` = lowercase hex SHA-256 of one compact JSON array whose
elements are the canonical JSON of projected messages `0 .. count-2` (sorted keys, no spaces, no HTML or non-ASCII
escaping, AD-11). For `count` ≤ 1 the array is `[]`. Thinking and redacted-thinking blocks enter as their type only,
so a signature change does not change lineage. Lineage is computed on the incoming projection. `strip_thinking`
edits only the forwarded body and the client resends its own history, so a strip does not change the next request's
lineage (AD-56).

### 6.1 Failure signature

Use tool results with `is_error` (`claude-model-router` `lib/facts.mjs:79-139`). Remove ANSI codes. Normalize line ends. Mask `file:line` and durations. Compute 64-bit FNV-1a over UTF-16 code units. Print lowercase hex without padding. A repeat is two errors with the same signature and an edit tool call between them, in the last 40
messages. An edit tool call is a `tool_use` with `act` `code` or `docs` (§5.1). The projection carries no command,
so a shell command that writes a file is `ops`, not an edit. This differs from `claude-model-router`
`lib/facts.mjs:69-73` (AD-57).

## 7. State in Redis

### 7.1 Keys

| Key                         | Type   | Expiry                                 |
| --------------------------- | ------ | -------------------------------------- |
| `rr:s:{<scope-hash-hex>}`   | Hash   | `state.scopeTtl`, reset on each write  |
| `rr:h:<tenant>:m:<model>`   | String | The hold length                        |
| `rr:h:<tenant>:a:<account>` | String | The hold length                        |
| `rr:d:{<event-hash-hex>}`   | String | `state.pendingTtl`, set on first claim |

The scope key holds the scope record. Model and account hold keys store only the marker `1`. The error class selects the TTL. The key stores neither the class nor a count.
The scope hash derives from tenant, group, principal, session and child (§3). The scope key holds no raw IDs.
Hold keys keep the tenant identifier. None of these keys holds prompt text. A non-serving proposal does not write its proposed route to the pin or hold state.

The event hash joins its parts with a 0x1F separator and hashes the result with SHA-256.
Outcome parts are `o`, `tenant`, `attempt_id`. Attempt parts are `a`, `tenant`, `attempt_id`, `model_id`,
and depth (`0` for null primary, `1` for fallback). A claim does not renew an existing key.

A tenant ID contains no `:` (§3 admission). The `:m:` or `:a:` separator ends the tenant ID. The rest of the key is the whole model or account (AD-58).

### 7.2 Scope record fields

Each field value is compact JSON. `ver` and `n` are integers. For an Auto pin installed at selection, `pin.proposal` holds the selecting sequence and change fence `{n, ce}`; omit it for a confirmed pin or Table pin. A pinned continuation carries this marker unchanged. Any known success that writes the Auto pin clears it: either the proposing sequence, or a later non-stale pinned continuation that served the route. Clear it even when a fallback has the same sequence. This distinguishes a later failure from an already confirmed route. A new automatic selection replaces the marker. A lineage reset removes it with the pin. Pending expiry or eviction alone does not invalidate the proposal; an outcome without a matching pending entry changes nothing. The marker is internal state, not part of the adapter wire protocol. `lin.recover`, when true, marks the recovered loop (§7.3). Omit it otherwise. Store the original §6 turn classification in `lin.turn`, before any treatment as a new ask. For a new ask, `lin.origin` records the provider and history-ownership evidence used by the move gate before staging, including unknown values.

| Field   | JSON shape                                                                                                                                                                                                                                                                                                                                                                                                                                         |
| ------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ver`   | int, +1 on each write                                                                                                                                                                                                                                                                                                                                                                                                                              |
| `n`     | int, request counter                                                                                                                                                                                                                                                                                                                                                                                                                               |
| `rd`    | `0` or `1`, review deferred to the next eligible continuation (section 7.3). Starts at `0`                                                                                                                                                                                                                                                                                                                                                         |
| `lin`   | `{"c": count, "h": prefix_hash, "na": true?}`. `na` is present only when Begin treats a continuation as a new ask.                                                                                                                                                                                                                                                                                                                                 |
| `pin`   | `{"m": model, "e": effort, "d": domain, "p": provider, "own": requiresOwnHistory, "seq": n, "tier": tier or null}` or absent                                                                                                                                                                                                                                                                                                                       |
| `run`   | `{"d": domain, "p": provider, "own": requiresOwnHistory, "seq": staging request sequence, "o": first staged assistant ordinal in this domain, "m": last staged model, "e": last staged effort}` or absent                                                                                                                                                                                                                                          |
| `pend`  | `{"<attempt_id>": {"m","e","d","p","own","seq","exp","c","tier","pt","fb","r","v"}}` (details below)                                                                                                                                                                                                                                                                                                                                               |
| `lease` | `{"a": attempt_id, "exp": ms, "ok": 1}` or absent. `ok`: set when this attempt's `success` settles                                                                                                                                                                                                                                                                                                                                                 |
| `rate`  | `{"n","tier","act","conf","p","cont","phase","obs","at","due","t","k"}` or absent. `n`: originating request sequence. `p` and `cont`: tier probabilities and continuation probability. `phase` uses the advice shape in section 6. `obs`: review snapshot message count, or null for other ratings. `due`: late rating not yet used. For a due rating, `t` is the original decision clock (null for a review), and `k` is the originating vote cap |
| `vote`  | `{"l": [[tier, n, k], ...], "reset_n": int, "t": int, "m": 0 or 1, "dwell": int, "route": [model, effort] or null, "from": int}`                                                                                                                                                                                                                                                                                                                   |
| `auto`  | Auto state or absent: `{"demand","headroom","demandCause","routedDemand","seq","mode","cat","cc","ce","act","be","fb","ep","obs","tmp"}` (below)                                                                                                                                                                                                                                                                                                   |
| `goal`  | `{"o": ordinal, "h": hash}` or absent                                                                                                                                                                                                                                                                                                                                                                                                              |
| `prov`  | `[[ordinal, provider, domain, fingerprint], ...]`, at most 32, oldest out                                                                                                                                                                                                                                                                                                                                                                          |
| `cache` | `{"<identity>": {"at": ms, "reads": int, "in": int, "out": int}}`, at most 4, oldest out                                                                                                                                                                                                                                                                                                                                                           |
| `fail`  | `{"sig": hex, "count": int, "esc": hex or null, "idx": int or null, "seen": [signature, index or null] or null, "hold": int}`                                                                                                                                                                                                                                                                                                                      |

`effort_turn` is the original ordinal plus one of the active user message using the beta. Omit it when the
latest staged route uses the ordinary patch. `effort_changes` is an optional list of `{message: {before, effort}, attempt, anchor}`. The anchor is a SHA-256
of the canonical original message immediately before the insertion. Stage changes with the version-fenced
route commit, not a terminal outcome: the latter may be absent for a stream. An `apply_rejected` outcome
restores the staged `effort_turn_before` and removes a new control only if its attempt is still the latest
request. A retry that leaves the active ordinal unchanged has nothing to restore. A same-effort new ask
can advance the active ordinal without adding a control; its latest rejection restores the prior ordinal.
A newer request may already have replayed the control. This has the same staged-versus-served limitation as `run` (§7.3).
Clear the list and active turn on a lineage reset. Keep up to 256 changes; at the bound preserve existing
offsets and the last effective effort if eligible instead of discarding the oldest control.

`output` is a separate map from output identity to `{ "at": ms, "out": int }`, at most four entries. Its identity uses the provider, gateway model group and actual served effort, even when `cache.effortScope` is `shared`. Samples from deployments of the same group share that identity because the next deployment is not known at nomination. On insertion beyond the bound, evict the entry with the oldest `at`; break equal-time ties by the lexicographically smallest identity. An absent map is empty. Keep this map across lineage resets, like cache data. Do not infer an effort sample from an older shared cache entry.

A scope keeps at most four pending entries. Evict rating-only entries first (section 7.3), then the oldest normal entry.

- `c` is the request message count.
- `pt: true` records an alias passthrough (AD-87). Omit `pt` for an explicit selection, even if it matches the alias default.
- `auto_shadow: true` marks an entry staged by the Auto engine in `shadow` rollout (D69). Capture it on every staging path and keep it through restage; omit it otherwise. It is internal state, not part of the adapter wire protocol.
- `auto_recovery: true` marks an entry staged in history recovery (`lin.recover`) while the Auto engine serves in live rollout (D69). Capture and keep it like `auto_shadow`, and never set both. It is internal state, not part of the adapter wire protocol.
- `fb` is the optional one-hop fallback `{m,e,p,own,tier}`. Both primary and fallback snapshot provider and `requiresOwnHistory` at staging. Store `own` as a boolean, even when false.
- `r` is optional and uses the shape of `rate`.
- `v` is an optional vote add with its decision-time cap (§7.3).
- `effort_beta` is true when the staged request uses the D66 replay rather than the top-level patch; otherwise omit it. `effort_turn_before` saves the prior active turn only when the attempt changes it. Zero denotes no prior active turn.

`vote.l` is the trailing list of rated tiers, in ascending request sequence `n`, newest last. Each entry keeps
its originating cap `k`.
`vote.reset_n` marks the last reset. `vote.t` counts policy decisions, and `vote.m` says whether the current
lineage has a measured Table reply or a selected Auto ask (§7.3). A new scope starts with an empty list and `reset_n`, `t`, `m`, and `dwell` set to zero. `route` and `from` start as null and zero: they record the last Table settled or Auto selected `(model, effort)` and the
message count at which its dwell started. `fail.esc` and `fail.idx` record the last consumed signature and the
message index of the repeated error. `fail.seen` marks an unconsumed escalation (section 7.3). These markers
start as null. `fail.hold` is the inclusive endpoint on `vote.t`, not a request sequence or a model or account
hold (section 7.1).

Parity (`claude-model-router`): The table policy adds the rated tier even on `same-tier`. Hold, no advice and
`uncertain` add nothing. Upgrade counts the trailing votes above the incumbent. Downgrade counts the trailing
votes at or below the candidate. Stop at the first nonmatching vote, not at a gap in sequence numbers. An
ordinary upgrade, jump or downgrade keeps the list. Escalation with a target clears it and starts a hold in
policy decisions before the cash gate (`lib/policy.mjs:52-124,176-179`). A table keyword or held-model stand-in
normally counts as a decision but keeps neither the proposed vote nor the escalation (`lib/route.mjs:213-225`).
A pinned continuation does not advance the clock (`test/route.test.mjs:189-203`). While `vote.m` is zero, use one
vote for both streak thresholds. Mass and move checks still apply. An empty list alone does not mean fresh
history (`lib/policy.mjs:73-78`; `lib/route.mjs:90,112-125`).

Auto adds the `auto` record and can attach `a` to `pend` (section 7.3, Auto state). The rest of the vote
record is shared. Auto votes compare against raw demand, not the tier of the last served model.

Dwell is request-based, not vote-based. The old router counts observed requests after the first served route or the
last change of `(model, effort)`. A same-task downgrade also needs a checkpoint since `vote.from` and at least
`minDwellRequests` (`lib/route.mjs:153-159,874-885`). For Table, update dwell on accepted `success` only, using the settled route. For Auto, count selected requests and use the selected route as specified in §7.3.

### 7.3 Scripts

![Version and lease checks govern begin, commit, rate and settle.](img/state-machine.svg)

**`begin` — Each `/v1/route`.** Load the record. Compare lineage (below). A lineage reset also drops the lease. Increment `n`. Compute `review_due`. An explicit Auto tier pin decides without acquiring or replacing a lease (see Auto state below).

Check these conditions in order:

1. On a table continuation, compare the repeated failure signature with the last consumed failure and `fail.seen`. If it differs from both, return `mode: decide`, reason `escalation`, with no lease or classifier call. A match skips only this check, not review or `late_rating`. A table new ask ignores `fail.seen` and evaluates escalation as part of its ordinary decision. Auto does not take this branch.
2. If a continuation has a usable stored rating and `rate.due` is set, return `mode: decide`, reason `late_rating`. Do not take a lease or call the classifier. If a review is due, set `rd = 1`. Do not clear `due` here.
3. For a new ask, a spawn or a due review, take the lease if it is free, expired or held by this attempt. The lease is `{"a": attempt_id, "exp": now + classifier.timeoutMs}`. Return `mode: decide`. If another attempt holds it, write a pending entry from `pin`. Return `mode: pinned`, reason `lease_busy`.
4. Otherwise, write a pending entry from `pin` and return `mode: pinned`.

A newer decision only ends another attempt's live lease if it supersedes the ask: an explicit tier pin, keyword, or a newer new-ask decision, including a held-model stand-in. If the decision takes no lease of its own, set the held lease expiry to `now` without changing its attempt ID. Opening repair, escalation (consumed or not), `late_rating`, review, and a pinned continuation's domain fallback do not shorten another attempt's lease. `rate` treats a callback after expiry as stale.

For a Table continuation, use the newest live pending route for the preceding lineage if its sequence is newer than `pin.seq`. Use that route for selection. On every branch, `run.d` is the open-loop domain anchor, including retries, reviews, escalation and late ratings. Return the record and `ver`. The script reads `now` from Redis `TIME`.

**`commit` — After a decision or review launch.** If `ver` changed, return `conflict`. If this attempt holds the lease, release it as cleanup, not as a decision write. Exception (D61a): keep this attempt’s unexpired lease if the new ask outlasted its classifier wait and Go can retry it with an ordinary fallback. This includes a new ask that acquired its own lease after a reset. Opening recovery, on-time asks, and reviews do not take the exception.

If `ver` is unchanged, apply the clock and escalation rules below. Write the pending entry with the primary `tier`, any `fb` (both resolved by Go), and any `r` or `v`. Clear `rate.due` except where the rules below keep it. Increment `ver`. If `lease.a` is this attempt, keep the lease only when Go passes `keep_lease` (a new ask past `classifier.deadlineMs` or a review launch). Otherwise, release this attempt's lease. Table ratings and vote adds become durable only through `settle` on a `success`, or through `rate` after a `success` (E3). Auto applies on-time decision votes at selection; late ratings retain the success requirement below.

**`rate` — Late rating.** Go calls `rate` when a classifier call ends after `commit`. It passes `r` and any `v` (below). If the call failed or timed out, it passes no rating. If `lease.a` is not this attempt or the lease expired, return `stale` without a change. Otherwise, release the lease and increment `ver`. If there is a rating, set its `due`. If `pend[attempt_id]` exists and has not expired, set its `r` and `v` for `settle`. Otherwise, if `lease.ok` is set, apply `r` and `v` to the record using the rules below. If neither condition holds, drop them and return `stale`.

**`settle` — Each outcome.** Find `pend[attempt_id]`. On `success`, apply `r` and any `v` not already applied at selection. For Table, if the reply is measured, update `vote.m`. Remove the entry. If `lease.a` is this attempt, set `lease.ok`. Auto selection and outcome rules below override the pin and dwell writes in this paragraph.

If there is no pin or `seq >= pin.seq`, make these additional writes:

- Update dwell. Set the pin model from `served`, not from the pending model.
- For the staged primary or fallback group, take the pin domain, provider and history-ownership flag from the pending entry. Otherwise, use the event-time catalog, and leave the flag absent if the catalog cannot resolve the served group.
- Take `pin.tier` from the pending primary or `fb` that matches the served pair. If neither matches, use null.
- If the fingerprint and served provider/domain are known, append `prov`.
- Update `cache` for the served identity with measured usage, including `out = usage.output`.
- When the served model and effort are known and usage is measured, update `output` for the served output identity with `at` and `usage.output`. An older success, a failed or rejected outcome, or an unmeasured reply does not update it.

An older success makes none of these additional writes. On `failure`, keep the entry until it expires. On `apply_rejected`, delete the entry. If `lease.a` is this attempt, also release the lease. An unknown attempt makes no change.

Exact and conflict retries distinguish passthrough by `pt`, not by the model, effort, tier or pin. Table
rechecks explicit routes against the current request and catalog, including holds. If the recorded route and fallback are still eligible, Table keeps them. If the reply changes and the retry owns a pending entry, Table restages the reply.
If a shadow conflict has stale lineage, the retry stages nothing. Otherwise, it stages the alias default with `pt: true`. Restaging to the alias default after an unavailable reply also records `pt: true`.

If `run` is absent or its domain or provider differs, set it to the staged provider, domain and assistant reply ordinal. This applies to every route-staging path, including restage and same-lineage retry, except a rating-only entry (below). Route staging stores the last model, effort and sequence. Until success identifies the serving group, store `run.own` as true if the staged primary or fallback requires its own history; otherwise store false. Keep this value when pending entries expire. On a success for `run.seq`, set `run.own` from the actual served group, including a fallback or a temporary route, using the same source as for the pin flag. Never update a newer `run`. Keep the staged model and domain as the open-loop anchor. Staging in the same provider and domain preserves the first ordinal. Lineage reset drops `run`. If a newer eligible pending entry remains, this recheck does not apply. Otherwise, a continuation rechecks the last staged route if the pin or alias default is history-incompatible with `run` or uses another provider. The gate uses the pre-staging anchor. If its model no longer matches, use an eligible replacement in the recorded provider and domain. Without one, return unavailable. A record without a saved provider cannot prove the anchor; do not substitute from the current catalog. The same guard applies to conflict reuse. An unresolved
reused route fails the guard.
If the guard fails or a conflict retry loses its route restage, the service returns unavailable. If this begin staged a pending entry, the service restages
it to the alias default. On a version conflict, the service reads the scope once. Except under D61a, it retries only if the lineage and
staged route are unchanged and no newer `begin` ran. A change in the original turn classification is not the same
lineage for conflict reuse. A stale conflict retry renders history from its first `begin`, not the winner's `run` or
provenance.

Under D61a, a late new ask can retry while it still owns an unexpired lease. A newer pinned `begin` (including
`lease_busy`) does not invalidate this retry. This includes an extension with a matching prefix. Stage the retry's
fallback under its own attempt and message count without replacing the newer `lin`. Normal entries have `seq > 0`.
An older-prefix retry uses `seq: 0` to mark a rating-only entry. These entries are best effort: at the four-entry cap,
evict them before any normal entry. A rating-only entry never updates `run`, including on restage, and cannot
supply a route for continuations or retries. Its success applies `r` and `v` but records no observations, including
`vote.m`, pin, run, dwell, cache, or provenance. Success still removes the entry and sets `lease.ok` if it owns the lease.

A version-matched commit for a newer new ask or an override that supersedes the ask clears `due` in advice already
staged on rating-only entries, with or without an owned lease. It keeps their `r` and `v` for settlement and does not
change ordinary pending advice or the rules for `rate.due`.

Hand off advice only after the conflict retry stages a settleable entry. If the retry cannot stage or fails, the
classifier job releases any remaining live lease it owns without applying advice. `rate` and `settle` keep their
success requirement. Once the rating is durable, the next eligible continuation can use it as `late_rating`, even
if it follows a newer `lease_busy` new ask with no rating of its own. A lineage reset, lease takeover, or
superseding decision that expires the lease makes a later callback stale.

**NOT CHECKED:** `run` reflects staged routes. A passthrough after staging can leave history from another
domain under `run`. E7 and R1 measure this rate and tune the wait and the deadline. They do not gate catalog admission. The flow counter
`late_reply_staged` counts known staged requests that exceed the service budget.

A cleared `rate.due` is absent, never false or null. A set `due` is `true`. `commit` removes it except where noted below.
A lineage reset also removes it. `begin` treats an absent `due` as not due.

Auto's failure comparison uses the index of the second error's message
(`claude-model-router` `lib/facts.mjs:79-90`, `lib/auto-engine.mjs:70-80`).

A usable late rating has valid classifier advice (section 6) and belongs to the current lineage. A due review
skipped for `late_rating` remains due on the next eligible continuation even off the regular interval. A review
launch clears `rd` in `commit`. A new ask or lineage reset also clears it. `reviewEveryRequests = 0` disables
reviews even when `rd` is set. On a review launch, return the eligible pin, or the alias default if the pin
is missing or ineligible. Return `review` unless a higher-priority reason applies. Do not wait for the
classifier. Process the answer through `rate`.

**Decision clock.** A version-matched `commit` advances `vote.t` once for a new ask or spawn, even if the
classifier misses the deadline. Table tier pins, keyword and held-model stand-in decisions count, but write
no vote or escalation reset. Pinned continuations and pinned conflict retries do not count. Launching a review
only records the pending route and keeps the lease. It does not advance `vote.t` or clear `rate.due`. A failed
or timed-out review releases the lease without changing policy state.

**Escalation.** Table takes the lowest tier above the settled pin's tier whose route differs from the
served `(model, effort)` pair, capped at `high`. If none differs, the escalation is unconsumed. Run the
resulting target through the usual gates (`claude-model-router` `lib/route.mjs:578-587`).

Go resolves the primary and one-hop fallback table tiers when it decides. It uses the accepted activity's
sparse overrides over base `routes`. Keep the chosen tier when it maps to the pair. Otherwise store the
highest matching tier or null. `commit` stores these resolutions with their pairs. A conflict retry copies
them with the route instead of resolving them again. `settle` uses the recorded tier for the served pair,
or null when neither pair matches. Redis scripts do not read the catalog.

At escalation, keep `pin.tier` if it still maps to the served pair in the current activity table. If it is
null or no longer matches, use the highest matching tier in that table. If no tier matches, use the alias
default and `gate_rejected` without consuming the escalation. Auto demand and override rules are unchanged.

A new escalation with a target takes precedence over an existing hold. When policy consumes
it, `commit` advances the clock (unless already counted for this decision), clears `vote.l`, sets `vote.reset_n`
to the request's `n`, and writes `fail.esc`, `fail.idx` (null for table), and `fail.hold`. It also clears
`fail.seen`. Table takes `escalationHoldTurns` from the originating mode config. Auto takes it from base
`policy` (below). Go passes the inclusive endpoint `t + escalationHoldTurns`. This write stands even if the
outcome fails or the cash gate keeps the incumbent. It does not change the pin. Any version-matched decision
that evaluates a new repeated failure but cannot consume it (no target or a held-model stand-in) records it in
`fail.seen`, including on a new ask. Table stores a null index. An unconsumed continuation escalation only
marks the failure and writes its pending route. It does not advance the clock, clear `rate.due`, use that rating
as advice, add a vote, or reset votes or the hold. A new ask still follows the ordinary decision clock and vote
rules.

**Late decisions.** The move gates use the stored `p` for directional mass (`massAbove`, `massAtOrBelow`),
including `jumpConfidence` and `inLoopMoveBar`, and `cont` for `sameTaskOf`. An ordinary decision with `t <= fail.hold` adds no vote. For a new ask that misses
its deadline, the late `r` carries the ask's `t`. `rate` can supply a `v` computed against the current `pin` only if
the originating ask was eligible to vote. The `late_rating` decision does not advance the clock. It checks the hold at
that same `t` and uses the existing streak without adding that answer again. It writes neither `r` nor `v`. A review answer instead
carries `t: null` and no `v` when `rate` first stores it. The `late_rating` decision that consumes it uses the
next `vote.t` and checks the hold then, not at review launch. Count one eligible add from the answer when
checking the streak. A version-matched `commit` advances `vote.t` and stages that add as `v`. For Table the add becomes durable on `success`; Auto installs an eligible on-time add at selection as described below.

**Applying `r` and `v`.** In both `settle` and `rate`, an incoming `r` replaces `rate` if none is stored or if its `n` is greater
than the stored rating's `n`. A continuation without a rating cannot suppress one.
`v` is `{"n": int, "add": tier, "k": int}`. For any add, use the classifier request's sequence and its
`k = max(upgradeVotes, downgradeVotes)` from the originating mode config. Scripts never read catalog config.
If `v` is absent, `n <= vote.reset_n`, or `n` already has a vote, leave the list unchanged. Otherwise insert
`[add, n, k]` by `n`. Fold the resulting list from oldest to newest: append each entry and keep only the
newest entries up to that entry's `k`. Go uses the same fold to count a proposed add before `commit`.
Known limit: a late add cannot recover entries already dropped by a cap. With a mode change and out-of-order
settlement, the list can therefore be shorter than if all successful adds had settled in order.

**Measured history (Table).** This update applies only to a known pending `success` in the current lineage. If the served model is known and all usage counts are nonnegative, check `input + cache_read + cache_write > 0`. If the sum is positive, set `vote.m` to one. A stale pin
sequence does not block this update. Missing or unmeasured usage leaves the flag unchanged
(`claude-model-router` `lib/route.mjs:889-895,915-920`).

Table dwell update in `settle`: compare the served model and the pending effective effort with `vote.route`
(fallback keeps the effort, section 1). If the pair changes, including the first accepted `success`,
store the pair, set `vote.dwell` to zero and set `vote.from` to the pending `c`. Otherwise increment
`vote.dwell` once. Duplicate or stale outcomes do not update dwell.

Lineage compare in `begin`:

| Case                                                              | Result                                                                                                                                                                                                                   |
| ----------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| No record                                                         | New scope                                                                                                                                                                                                                |
| `count > lin.c`, the prefix matches the stored one                | Normal. Store the new lineage                                                                                                                                                                                            |
| `count == lin.c`, same hash and same original turn classification | A retry of the last request. Reuse its pending entry, or `pin` if settled. Use the active temporary pin for a matching Auto override (below). The retry inherits the effective new-ask turn from `lin.na`, when present. |
| Any other case (compaction, edit, a fork)                         | Lineage reset: keep holds and cache data, drop `pin`, `pend`, `prov`, `run`, `goal` and `rate.due`, reduce `auto` to `{"act": ...}` if present, and treat as a new ask                                                   |

On a lineage reset, also clear `vote.l`, set `vote.reset_n` to the previous `n`, clear `fail.esc`,
`fail.idx`, and `fail.seen`. Set `fail.hold` and `vote.m` to zero. Keep `vote.dwell` and `vote.route`, and clamp
`vote.from` to the new message count (`claude-model-router` `lib/route.mjs:112-146`). The reset drops pending
entries and the lease, so pre-reset attempts cannot apply operations.
A reset, or a new scope, whose request holds an assistant message has no `run` anchor and no pin. It has no proof of
continuity (section 3). As a new ask, it can make any move that section 10 allows, including a cross-provider move.
Its reply strips every thinking ordinal. Explicit targets and their fallbacks remain subject to the history gate (§3). As a continuation
by section 6, it is served by the alias default with no move, and its reply strips thinking (section 3). For the
rating and the reason, that continuation is a new ask. On a scoped continuation with no anchor or pin, `begin`
sets `lin.recover` before staging. Keep it through staging, settlement, exact retries and same-lineage conflict
retries. Clear it on a genuine new ask, not when rating treats a continuation as one. A change between an actual new ask and a continuation at the same count and prefix is a lineage reset, not an exact or same-lineage conflict retry. A replacement continuation starts recovery if the reset leaves no anchor or pin. A replacement genuine ask clears recovery. On a lineage reset, recompute recovery from the
incoming request and reset record. The opening repair uses `model: null` and no fallback. Replay it only if the
requested alias still resolves to the original staged group, provider and domain. Otherwise use the saved route
only if it passes the anchored compatibility and admission checks. If it cannot be verified, return unavailable.
For this unavailable opening retry, do not stage or restage the current alias default. Remove only that retry's
pending entry, if any, and preserve the original `run` and lineage. This exception also applies on conflict and
after the original pending entry expires.
Later continuations use the usual anchored model selection rules. Recovery does not make an effort-only move.

Every successful repair in recovery strips all thinking ordinals and removes `/thinking` and `/output_config/effort`.
Keep unrelated output settings. These removals take precedence over effort patches for the selected route.
The edited body does not prove a catalog effort. In recovery, stage `e: null` for the primary, fallback and `run`.
On success, settle the served model with `e: null`. Preserve the route and provenance, but do not update dwell or
cache observations, acknowledge an Auto route or demand proposal, or set reentry state from that outcome. Outside
recovery, an anchor with null effort still constrains provider and domain but supplies no measured effort or
stay price. Select a configured effort on a genuine new ask using the usual gates for unknown cost.
Only use deployments that keep thinking off in the final provider body after defaults and translation. The adapter
must verify this for the alias default and any explicit target or fallback before applying the repair. If it cannot,
reject under the failure boundary in §4. LiteLLM can inject thinking from effort or deployment defaults
(`litellm/llms/anthropic/messages/native/transformation.py:573-618,728-733`, `litellm/router_python_core.py:6818-6833`, v1.109.0).
Under the Auto engine, a lineage reset also drops a pending review rating (`rate` with `obs`), because its cursor points into the discarded transcript.

The prefix match uses the stored hash of messages `0 .. lin.c-2`, so the script receives both hashes from Go.

On a `commit` conflict, Go runs `begin` again once. If the new record has a pending entry from another attempt with the
same lineage, the reply uses that route. Else the reply uses `pin`, or the alias default. No third try. A losing
`commit` writes nothing. The release of its own lease is cleanup. The retry's `begin` takes no lease and returns `mode: pinned`.
On the same lineage, the retry creates its own pending entry and settles the route it used. On a stale lineage,
the retry keeps the winning lineage and its pending entries.
It returns the settled `pin` or the alias default, deletes only its own old pending entry if present, and stages nothing.

Bounded wait: a continuation whose lineage has an unsettled attempt waits up to 400 ms (provisional) for its outcome,
re-reading the record (each Redis call keeps its 25 ms timeout). If the outcome settles, the reply uses the settled
`pin`. If not, the request continues as an ordinary continuation (AD-76; the E3 review proposed a new decision, whose
rules are not specified). The wait defaults to off. If the wait is off or expires, step (4) uses the newest eligible unsettled
route as the provisional pin. In E11 loopback, the next route arrived first in 0/1,000
idle pairs and 165/1,000 pairs at 20 concurrent loops (loaded p99 +119.204 ms, max +326.313 ms). Those figures measure
arrival at the stub, not settlement. The wait cannot recover a dropped outcome. R1 must count queue drops. For each matched pair, it must record outcome queue residence and service-side arrival. It must also record the time from next route arrival to actual settlement (**NOT CHECKED**) (E11, `experiments/spike/E11.md:65-78,109,114`;
`llms/anthropic/messages/native/streaming_iterator.py:512-543` defers or enqueues logging). Unless §4's verified native stream confirmation applies, streamed attempts emit no `success` outcome. This blocks served-route settlement, `lease.ok`, late-rating application and the bounded wait's settled-outcome path for streams (**NOT CHECKED**, `experiments/spike/E11.md:105,115`). Auto selection state is installed independently of that outcome, as specified below.

A request that needs the classifier lease while another attempt holds it does not call the classifier. It uses `pin`.

#### Auto state

When Auto takes its first classifier lease outside history recovery, `begin` writes partial `auto` state with only
`act: null` (D61a). The marker identifies the serving engine without initializing demand or advancing the clock.
An opening repair and its recovery continuations do not create this marker. The first Auto policy decision
initializes the full record at commit. On lineage reset only `act` survives until Auto is reinitialized.
The full record has these fields:

| Field          | Shape and meaning                                                                                                                                                                                                                                              |
| -------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `demand`       | Integer 0–3 (`micro`, `low`, `medium`, `high`). Raw demand, independent of the serving route. Starts at the configured baseline tier's rank.                                                                                                                   |
| `headroom`     | Boolean, initially false. A stronger eligible request is still wanted after an exhausted escalation.                                                                                                                                                           |
| `demandCause`  | `classifier` (initial) or `escalation`. Changes when demand is accepted from advice or a failure is consumed, not on a physical move alone.                                                                                                                    |
| `routedDemand` | Number 0–3 in half steps. Effective demand accepted by the automatic route. Starts at the incumbent's declared capability for its actual supported effort and applicable activity, using the fallback in section 10 if needed.                                 |
| `seq`          | Request sequence of the last write of `demand`, `headroom` or `demandCause`; initially zero.                                                                                                                                                                   |
| `mode`, `cat`  | Last selected automatic mode and catalog/eligibility fingerprint. `cat` is a SHA-256 hex string over canonical JSON. Both are null until the first eligible selection.                                                                                         |
| `cc`           | Pending operator change cause: `mode`, `catalog`, or null (initial).                                                                                                                                                                                           |
| `ce`           | Null (initial), or `{"n": int, "mode": mode, "cat": hex}` for the latest distinct automatic mode/catalog proposal. This fences acknowledgements; it is not accepted operator evidence.                                                                         |
| `act`, `be`    | Retained activity (catalog activity or null), and whether the latest advice or tool evidence supports bounded execute (boolean, initially false).                                                                                                              |
| `fb`           | Request sequence of the fallback that made the automatic incumbent, or null (initial). Enables reentry.                                                                                                                                                        |
| `ep`           | Request sequence of a consumed escalation awaiting route acknowledgement, or null (initial).                                                                                                                                                                   |
| `obs`          | Newest success sequence applied to shared cache, output and provenance, initially the last such confirmed pin sequence or zero.                                                                                                                                |
| `horizon` | Optional D72 demand history for this scope. Omit in partial state and before the first sample starts. |
| `tmp`          | Null (initial), or `{"n": int, "tier": tier, "kw": keyword or null, "discount": 0 or 0.5, "pin": pin or null}` for a temporary pin. `n` identifies the request that opened it; `pin` has `m`, `e`, `d`, `p`, `own` and `seq`; the override has its own `tier`. |

**Request horizons (D72).** Only live Auto with `policy.adaptiveEconomics` tracks request counts.
This is a demand observation like dwell, not proof of service, output, cache warmth or quality.
Use only the existing scope. No cross-session learning or additional request to the classifier.

- `auto.horizon` has an optional `active` (a phase other than `uncertain`), a required `count` (the current
  request count, zero iff inactive), and a required `samples` map (at most five specific phases).
  Each present phase has a list of its last one to five completed counts, oldest first.
  Counts are unsigned 32-bit integers, positive
  for completed samples. Saturate on increment. Omit the whole field if there is no history.
- At a distinct new ask, `begin` closes the previous window before selection: append its count to that
  phase's list, drop the oldest if the list exceeds five, then clear active and count. A distinct continuation increments the active count.
  Count demand even if the request fails. Do neither on an exact retry or a conflict retry.
  A missing final boundary never supplies a completed sample.
- At the version-matched selection that installs an eligible automatic new ask's on-time vote
  state (D69), start the new window with count one if the ask has a specific accepted phase
  (phase probability at least `activityMass`, independent of the activity label). Do not start it for an explicit override,
  recovery, a late rating, an unclassified ask or a retry. Settlement never updates the window.
  Clear history on lineage or engine reset or when a non-retry begin observes shadow or the
  option disabled. Scope expiry discards all samples.

Initialization follows `claude-model-router` `lib/auto-engine.mjs:16-31,181-193` and `lib/auto-route.mjs:134-164`.
Go uses the automatic incumbent, or the alias default if none is known, never the temporary route. A mode
or catalog change does not reinitialize demand. A lineage reset keeps only `auto.act`, drops pending entries and clears Auto votes and failure markers. For reinitialization,
`vote.route` can identify the prior automatic incumbent if it is still eligible. The gateway treats the reset
as a new ask and ends a temporary pin. The reference can preserve the pin on a reset inside its turn.
When the serving engine changes, drop incompatible demand, votes, escalation state, temporary pin and in-flight
rating work. Retain physical observations. An anchored recovery continuation in the same lineage keeps its
provider and domain constraints; do not promote it to a new ask. Otherwise, start the new engine at a new decision.
Outside recovery, a live lease or staged or settled rating advice without an Auto marker identifies Table, even
before its first decision commit (D61a). An empty rating-only entry after classifier failure is not Table evidence.
An old-engine conflict retry or late callback cannot delete a pending route staged by the new engine.
A shadow proposal does not write this state (`hooks/native-router.mjs:3927-3952`).

**Activity and change evidence.** Use this answer's accepted activity column when available, otherwise the
retained `act`. If activity routing is off, use no column. Use this same rule when reinitializing after a lineage
reset: keep the prior `act` for that initialization, not the prior `be`. `commit` applies the accepted activity
from advice, including a keyword turn. If there is no accepted activity, keep `act` unchanged. With new advice, set `be`
only for accepted activity with accepted phase `execute`. Otherwise, clear it. On an unpinned continuation with
activity routing enabled, Go uses the projected `act` values since the turn or last applied review. Code edits
take precedence over docs edits, then `ops`. Go supplies `code`, `docs` or `ops` as the new `act`. `code` and `docs` also
clear `be`. For pinned replies `begin` can apply this observation without a policy tick. Explicit tier pins and
temporary continuations do not update these fields. `rate` stores phase and its probability. It never writes
`act` or `be` (`lib/auto-route.mjs:25-46,145-153,289-299`).

For an unpinned automatic decision, Go computes `cat` from the catalog inputs (models, policy, cache and
activity configuration) and the set of allowed aliases. Allowlist order alone, temporary holds, recent usage
and cache warmth are not changes. Compare mode first, then `cat`, then use existing `cc`. Unset identity on startup is not change evidence. At unchanged effective
demand, that cause supplies evidence for an otherwise eligible stronger move. The ordinary move tax bar still applies. Stage current mode and `cat` with proposed `cc` in
`pend.a`. Keep `cc` in that payload only when the proposal neither moves nor accepts the same route and effective
demand still equals `routedDemand`. Otherwise, stage a clear. `commit` changes `ce` when a different pair is
proposed and tags the payload with its `ce.n`. Identical pending pairs share the fence. Overrides do not consume
change evidence (`lib/auto-route.mjs:85-89,285,349-352`; `lib/auto-engine.mjs:458-461`).

**Demand and the serving route.** Auto appends definite votes even at the current demand. It tests the trailing
streak above raw demand for upgrades and at or below the candidate rank for downgrades. Use the Auto policy's
vote thresholds and mass bars without physical switch tax or table mode overrides. Fresh history uses one vote
for either direction. The Auto handoff exception can reduce the downgrade threshold to one vote. A handoff
is not a failure, review, or progress notification. It needs accepted activity, enough mass on the lower
tier, and either low continuation probability or a verified reporting checkpoint. For the selection requirement in section 10,
bounded execute can lower effective demand by a half step, never below zero or accumulated into `demand`.
A new escalation, pending escalation, hold or headroom disables that discount. These rules use the policy's accepted activity,
phase and checkpoint facts, including stored phase evidence when using a late answer.
An ordinary accepted demand change sets `demandCause: classifier` and clears headroom. Selecting the same
physical route can accept changed effective demand without switching or resetting dwell. A blocked move does
not advance `routedDemand` even if raw demand changed. Cheaper physical moves need dwell even off the same task
(`lib/auto-engine.mjs:67-137,389-410,437-470`; `test/auto-engine.test.mjs:401-421`).

**Writes and ordering.** Go attaches `a` to the pending entry when there is Auto state to apply:

- `{"n","demand","headroom","demandCause"}` for an ordinary demand update (`n` is the decision sequence).
- `{"accept": level}` when an unpinned proposal accepts effective demand.
- `{"tmp": n}` for a temporary pin attempt.

Demand update and acceptance
can share one `a`. A temporary pin tag is exclusive. An automatic decision with an eligible selection stages `a.change` as
`{"ce": n, "mode": mode, "cat": hex, "cc": cause or null}`. For a selected reentry or same-route adoption,
`a.fb` carries the `fb` sequence to clear. When a proposal can acknowledge a pending escalation,
include `a.esc` with its `ep` sequence. An exhausted selection that retains its incumbent cannot acknowledge
the escalation. A conflict retry that reuses a pending decision copies its `a` and
keeps the original decision sequence. Go computes values. Scripts do not select routes.

- `commit` initializes the record if absent and stages ordinary changes in `pend.a`. A consumed Auto escalation
  instead writes its new raw demand state and `auto.seq = n` atomically with the vote reset and failure marker.
  It sets `ep = n` only if it selected a stronger eligible route awaiting acknowledgement. Otherwise, clear `ep`.
  An unconsumed or conflicting commit does not apply an escalation update.
- At a version-matched unpinned selection, apply raw demand, headroom and cause only when `a.n > auto.seq`, independently of `pin.seq`; set `auto.seq = a.n`. Install the selected route as the proposed automatic `pin` if its sequence is not older than `pin.seq`. Apply `a.accept`, `mode`, `cat`, `cc` and the `fb` or `ep` clears at that selection only if `a.change.ce` still equals `auto.ce.n`; match `a.fb` and `a.esc` against their current markers before clearing them. An ineligible, conflicting, stale, rating-only, recovery or shadow proposal cannot install automatic selection state. The configured Auto engine in shadow uses the alias default as the selected route, not its unserved proposal. Identify shadow settlement by the entry's `auto_shadow`, captured at staging, not by `pt` or the current catalog: a catalog reload or a live alias passthrough cannot change it. On a known success of an `auto_shadow` entry, shadow keeps its pre-D69 learning: it applies raw demand, votes, dwell and measured history for the served alias default, and never installs a proposal, acceptance or acknowledgement. A live `pt` entry without the flag applies none of that shadow learning. A temporary override keeps the automatic pin parked.
- Auto `vote.m` means a selected automatic ask exists in this lineage, not measured usage. Set it after an eligible automatic ask is selected, so that ask itself uses the prior value; retain the existing reset rule. Install its eligible on-time vote once at selection, using the sequence-ordered fold and reset guard. Do not apply it again on success. Late ratings and their votes still require a successful outcome or `lease.ok`. Table keeps measured-history semantics, also in recovery. A known success of an `auto_recovery` entry follows the recovery settlement rules and leaves `vote.m` unchanged, because a recovery request is not an automatic selection. Identify it by the flag captured at staging, not by the current engine or catalog. For Auto, this changes both the fresh-history vote threshold and the unknown-cost/tax gate that tests `vote.m`; these gates must use selected history, not inferred usage.
- Count dwell at selection once per distinct eligible automatic request, including pinned continuations. Compare the selected pair with `vote.route`: on change set the pair, `vote.from` and zero dwell; otherwise increment dwell. Exact retries, stale conflicts and duplicate outcomes cannot count again. A temporary override keeps the automatic route and checkpoint parked; count its distinct selected requests as dwell only after automatic dwell starts.
- A proposed pin is effective for the next selection, including dwell, votes, tax, margin and same-route gates; absence of an outcome does not force reselection. It is not evidence that the provider served it. On explicit `failure` or `apply_rejected`, invalidate only a pin whose `proposal.n` and `proposal.ce` match that pending selection; never roll back a newer pin, demand, votes, dwell or change state. A continuation's failure does not invalidate its originating proposal. Example: selection 4 proposes A, its success reports fallback B, then a late failure for 4 arrives. The success clears `pin.proposal`, so that failure cannot remove B, even though `pin.seq` is still 4. Keep decision demand and votes. A later decision with no eligible pin uses the normal forced path. Pending-entry removal, holds and lease cleanup retain their existing rules. No outcome leaves the proposal effective. The reference installs proposal state at selection (`lib/auto-route.mjs:386-409`); it separately observes served requests (`lib/route.mjs:1012-1030`), so the gateway's sequence-fenced invalidation is a concurrency safeguard, not a claim of identical failure handling.
- A known success may replace a non-stale proposed pin with the actually served primary or fallback, using the pending provider and domain snapshot. Reconcile dwell only when that success can write the pin under its sequence guard: do not count the request twice; a different served pair starts its dwell at zero. A fallback cannot retroactively acknowledge the selected route. Preserve the outcome-only shared observations and `lease.ok` rules.
- For every known Auto success, update shared `cache`, `output` and `prov` only if its request `seq` is not older than
  `auto.obs`. Then set `auto.obs = seq`. Apply the path's route guard as well for automatic `pin` or temporary
  `tmp.pin` and dwell, not as the shared observation guard. Opening, replacing or clearing `tmp` does not change
  `obs`. An old automatic success cannot replace newer temporary observations. The shared rating/vote rules
  still apply independently.
- On a non-stale automatic success with a served model different from the selected model, `settle` sets `fb = seq`.
  At the next unpinned, non-review decision, an eligible target can accept demand on the same route. It can also reenter on a different route. Neither path needs the mass, dwell or move-evidence gates. Compatibility and selection gates still
  apply. Stage the clear for reentry or same-route adoption. If there is no eligible target, leave it pending. A rejected or
  failed reentry leaves the original fallback eligible for reentry again. This marker does not change accepted demand, votes or
  the hold endpoint
  (`lib/auto-engine.mjs:413-414`; `lib/auto-route.mjs:62-81,328,344`).
- `rate` never applies `a`. AD-13 and AD-21 apply: a review launches without ticking, and a ready review answer
  takes priority over a due review after escalation. Its consuming decision ticks and stages one eligible vote
  and any demand update. A version-matched new-ask commit spends its tick even if the classifier is late.
  A retained new ask that lost its commit records its proposed clock in `r.t` but does not advance `vote.t`.
  In either case, use `r.t` and the recorded vote without ticking or voting again. Evaluate the late answer
  against current raw demand. Keep the rating's originating
  sequence and advice (AD-22). For a review, store its snapshot message count in `r.obs`, whether staged
  in `pend.r` or already durable. If the count has advanced at consumption, ignore the phase in that decision
  but retain tier advice. A lineage reset still fences the whole answer (`hooks/native-router.mjs:2375-2384`).
  Use the cap from that request's Auto policy, not a later catalog reload
  or the serving mode's table override. Go uses the shared sequence-ordered cap fold (AD-24).

**Escalation and headroom.** A new automatic ask (including spawn) or a decision consuming a review answer
checks for a fresh repeated failure. A plain continuation or late use of a new ask's answer does not. A fresh
signature/index raises demand by one (cap 3), sets cause to `escalation`, starts the hold and resets votes even
with no stronger route. Use the base Auto `policy.escalationHoldTurns`, never a table mode override
(`hooks/native-router.mjs:946`; `lib/auto-engine.mjs:70-84`).

Selection seeks a stronger eligible request. If it keeps the incumbent with `escalation-exhausted`, version-matched `commit` clears `ep`
and keeps `headroom: true` to retry on a later Auto decision. A stronger selection, including a later headroom retry, sets `ep` to its decision sequence at `commit`. It
is acknowledged by a matching, non-stale eligible selection under the `ce` and `ep` fences above. A later failure, rejection, fallback or old acknowledgement cannot clear a newer `ep`. An accepted ordinary demand change that clears headroom also clears `ep`
under the raw demand sequence guard. Go evaluates such an ordinary change without the superseded escalation
selection. This is not the table no-target case: the failure was consumed. Matching signature/index pairs
do not restart the hold. Unlike the reference, a plain gateway continuation does not rerun headroom selection
(`lib/auto-engine.mjs:95-125,295-309,324-370,416-424,488-494`; `lib/auto-route.mjs:167-181`).

**Temporary pins and keywords.** After recognizing same-lineage retries, `begin` clears `tmp` on a new ask
other than an explicit Auto tier pin. This is independent of whether the new decision can commit. An explicit Auto tier pin
gets a decision without acquiring or replacing a lease. A keyword ask with a busy lease decides with
unavailable advice and ends the held lease early without changing its attempt ID. The version-matched opening commit sets or
replaces the override and tags the pending entry. A keyword keeps the mode and can update `act` and `be`. It computes its pinned tier and discount from a temporary evaluation that writes no demand. Neither override
advances `vote.t`, adds a vote, clears `rate.due` or consumes a failure. Their continuations skip review and
escalation (`lib/auto-route.mjs:186-210,271-297`).

For a same-lineage retry of the active override, use its pending route or, if settled, `tmp.pin` instead of the
parked automatic pin. On an explicit tier-pin continuation, rerun same-domain selection every time. On a
keyword continuation or override retry, reuse the recorded route only while eligible. If missing or ineligible
(including after `apply_rejected` removes the opening entry), reselect from saved tier, keyword and discount.
If Go must select again on a continuation or retry, take `mode: decide`, reason `tmp_refit`, using the record
version returned by `begin`. The version-matched commit writes the actual refit's `m`/`e`/`d` and `tmp.n` tag
into `pend` in place of any reused entry. Do not acquire a lease or tick the override clock. If no route passes
the domain and eligibility gates, use the normal alias default without adopting it as automatic demand
(`lib/auto-route.mjs:204-210,322-331`; `test/hook-auto.test.mjs:552-576`).

The normal `pin`, `vote.route`, and `vote.from` stay parked on the automatic route during the override. On a
matching temporary `success`, use the served route for `tmp.pin`, provided its sequence is not older than
`tmp.pin.seq`. Apply shared observations under `auto.obs`. Count dwell at selection, not again on success, if the automatic dwell
has already started. Do not restart the automatic dwell or move its checkpoint. On the next automatic ask,
the parked route and cursor are already available. An outcome tagged for a cleared or different `tmp` cannot
change either pin, dwell, or Auto demand state. The gateway keeps the automatic cursor in place instead of
saving and restoring it. The reference restores `switchedAt` and `servedRoute` while its request counter keeps
running (`lib/auto-engine.mjs:53-66,475-498`; `lib/auto-route.mjs:271-297,330-343`;
`hooks/native-router.mjs:2537-2557`). A gateway fallback during an override is kept in `tmp.pin`, not restored as
the next automatic incumbent. The native router can promote an external fallback at the end of a pin
(`lib/auto-route.mjs:74-81,274-278`). That behavior is not part of the gateway's one-hop fallback path.

### 7.4 Provenance fingerprint

`output_fingerprint` = SHA-256 over the assistant message that the provider returned. If there are `tool_use` blocks, use the compact UTF-8 JSON array of their IDs in order. Use `,` and `:` separators. Do not escape HTML or use `\u` escapes for non-ASCII characters. Otherwise it is the ordered text blocks joined, cut to the first
512 Unicode code points, as UTF-8 bytes (E3). Shared Go and Python vectors go in the section 11 fixtures: two differently
ordered IDs, Unicode at the 512 boundary, and empty output. The adapter computes it from the response in the success callback
(verified in E3 for streamed Messages: 408/408 matched). On the next request, the service computes the same value for the
assistant message at that ordinal. An absent, evicted or mismatched entry means unknown provenance.
For each thinking ordinal on a scoped route, keep a fingerprint match only when its saved signature domain matches
the destination. If provenance is unknown, keep the block only when `run.d` is the destination domain and the
ordinal is at or after `run.o`. The last staged `run.m` and `run.e` anchor continuation selection after pending
entries expire. Strip all other thinking ordinals. The service never moves across domains in an open
tool loop for which it holds a `run` anchor or a pin. A scoped continuation in recovery follows the thinking-off rules of §7.3.
A `no_scope` route is not scoped.
It stays in the alias default's signature domain and does not emit `strip_thinking`.

### 7.5 Receipt

![The receipt combines fixed fields, the tenant and a truncated MAC before encoding.](img/receipt-layout.svg)

A receipt lets an outcome or attempt find the scope on any replica. Concatenate these fields in order:

1. Version byte `0x01`.
2. The 32 raw SHA-256 scope-hash bytes.
3. The route request's `attempt_id` (16 UUID bytes in RFC 9562 order).
4. The reply's `decision_id` (16 UUID bytes in RFC 9562 order).
5. The sequence as an unsigned 64-bit big-endian integer.
6. One byte for the tenant length (1–128).
7. The ASCII tenant bytes.
8. The first 16 bytes of HMAC-SHA256 over all preceding bytes.

Encode the result as unpadded base64url. Sign with the current HMAC key. During rotation, verify with the
current or previous key as in §5. On `/v1/outcome` and `/v1/attempt`, invalid base64url, version, tenant
encoding or length, total length, or MAC returns `401 bad_signature` and writes no state.

For `no_scope`, return a receipt with 32 zero scope-hash bytes, sequence 0, the actual request `attempt_id`,
and a valid MAC (AD-25). Verify it normally on both event endpoints. After verification, return `204` without
reading or writing scope state for this stateless receipt, even when Redis is unavailable.

## 8. Configuration

The catalog extends `claude-model-router` `router.json`. Its existing keys and defaults keep their meaning (`claude-model-router/docs/configuration.md`, "Policy defaults").

| Policy key              | Default |
| ----------------------- | ------- |
| `upgradeVotes`          | 2       |
| `upgradeBase`           | 0.75    |
| `upgradeSlope`          | 0.15    |
| `upgradePivotUsd`       | 0.5     |
| `jumpConfidence`        | 0.95    |
| `downgradeVotes`        | 2       |
| `downgradeMass`         | 0.9     |
| `downgradeSlope`        | 0.08    |
| `downgradePivotUsd`     | 0.5     |
| `downgradeHorizonTurns` | 5       |
| `continuationMass`      | 0.7     |
| `escalationHoldTurns`   | 2       |
| `cashCapUsd`            | 2       |
| `activityMass`          | 0.6     |
| `reviewEveryRequests`   | 4       |
| `minDwellRequests`      | 8       |

New keys:

`models.<alias>.outputScale` is an optional map from configured effort to a positive number. `policy.effortCeiling` is an optional effort level, unset by default. These settings apply as described in §10.

| Key                                 | Type                                     | Default (provisional)                                | Meaning                                                                                                                                                                                                                                                                                           |
| ----------------------------------- | ---------------------------------------- | ---------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `models.<alias>.provider`           | string                                   | required                                             | Provider name, for holds and moves                                                                                                                                                                                                                                                                |
| `models.<alias>.gateway_model`      | string                                   | required                                             | LiteLLM model group                                                                                                                                                                                                                                                                               |
| `models.<alias>.domain`             | string                                   | = provider                                           | Signature domain. Models in one domain accept each other's thinking signatures                                                                                                                                                                                                                    |
| `models.<alias>.efforts`            | map level → patch values                 | required                                             | Neutral level (`none` … `max`) to the provider fields                                                                                                                                                                                                                                             |
| `models.<alias>.account`            | string                                   | none                                                 | Quota account for account holds                                                                                                                                                                                                                                                                   |
| `models.<alias>.requiresOwnHistory` | boolean                                  | `false`                                              | `true`: a move to or from a model of another provider fails the compatibility gate (section 10)                                                                                                                                                                                                   |
| `models.<alias>.cache`              | object                                   | catalog `cache`                                      | Overrides the catalog `cache` block for this model. `mode` is `explicit`, `automatic` or `disabled`. `disabled`: the provider has no prompt cache. An unset `mode` is not free and not unknown: the move arm of a candidate with no retained cache observation is priced with no cache read (§10) |
| `policy.adaptiveEconomics` | boolean, base policy only | `false` | Use the D72 Auto request horizon and round-trip comparison. Omitted and false have the same catalog fingerprint as before D72. |
| `policy.inLoopMoveBar`              | number 0–1                               | 0.85                                                 | Probability mass for a model move inside a tool loop                                                                                                                                                                                                                                              |
| `policy.outputEstimateTokens`       | int ≥ 1                                  | 1024                                                 | Baseline output tokens before the `max_tokens` bound and effort scaling in §10                                                                                                                                                                                                                    |
| `rollout.state`                     | `off`, `shadow`, `live`                  | `live`                                               | For each group                                                                                                                                                                                                                                                                                    |
| `rollout.engine`                    | `table`, `auto`                          | `table`                                              | The engine that serves in `live`                                                                                                                                                                                                                                                                  |
| `state.scopeTtl`                    | duration                                 | `4h`                                                 | Sliding expiry of the scope record                                                                                                                                                                                                                                                                |
| `state.pendingTtl`                  | duration                                 | `10m`                                                | Expiry of a pending entry                                                                                                                                                                                                                                                                         |
| `holds`                             | map class → duration                     | rate limit 5m, overload 5m, server 2m, not found 60m | Hold length per error class                                                                                                                                                                                                                                                                       |
| `turn.harnessPrefixes`              | array of strings                         | list in section 6                                    | Text that is not a human ask                                                                                                                                                                                                                                                                      |
| `classifier.deadlineMs`             | int                                      | 300                                                  | Wait on a new ask                                                                                                                                                                                                                                                                                 |
| `classifier.timeoutMs`              | int                                      | active client's `timeoutMs`                          | Limit of one classifier call and of its lease. A call can run past `deadlineMs`. Not above the active client's value                                                                                                                                                                              |
| `classifier.active`                 | client id or null                        | null                                                 | The tenant's active client. The loader rejects an id that is not in `classifier.clients`. Null: every rating uses classifier-unavailable handling                                                                                                                                                 |
| `classifier.clients.<id>`           | `{api, endpoint, model, key, timeoutMs}` | G2 list                                              | An approved client (`docs/gates/G2.md` §3). `api`: `system-one` or `ollama`. `endpoint`: full URL, no placeholders. `key`: secret name, never its value. Use null only for a loopback endpoint                                                                                                    |
| `classifier.recentTurns`            | int 0–6                                  | 6                                                    | Turns of dialogue sent. 6 is the G2 limit. The loader rejects more                                                                                                                                                                                                                                |
| `classifier.maxTextChars`           | int 1–1200                               | 1200                                                 | Clip per text sent. 1200 is the G2 limit. The loader rejects more                                                                                                                                                                                                                                 |

If `rollout` is absent, import legacy `routingEngine: table` as `live/table`, and `auto` as `live/auto`.
With neither key, use `live/table`. D57 supersedes D28 for legacy `table` and `auto` import. Import legacy `shadow` as `shadow/table`. An explicit
`rollout` controls state and engine. Reject a legacy key that maps to a different engine. The legacy `shadow` key keeps its old meaning, compare only, and maps to the table engine (`claude-model-router` `lib/config.mjs:24,32,616-618`; `docs/configuration.md:195-203`). An engine `auto` in `live` serves like `off` until AD-70 is implemented.

Each `gateway_model` group has exactly one catalog alias (AD-84). The loader rejects a group assigned to more than one alias. `aliasDefaults` maps each routed alias to the `gateway_model` of exactly one declared catalog alias. An alias key is any non-empty identifier without whitespace. An alias key must not equal any declared `gateway_model`; the loader rejects the catalog. The catalog declares the routed aliases in these keys. The adapter's `routed_aliases` config selects which of them it acts on; when that list is absent, aliases that start with `router/` are routed (section 4). An alias whose last path segment is `auto-cost`, `auto-balanced` or `auto-quality` selects the cost, balanced or quality mode for the request; it must still appear in `aliasDefaults`. Any other alias, including `router/auto`, uses the catalog mode, which is `balanced` by default.
A missing alias has no inferred default. Alias, model, provider, domain, and account names are nonempty
identifiers without whitespace. A `models` key is an alias, independent of the native `id`. Route entries
name an alias and one of its configured neutral efforts. `routes` has one entry
per tier (`micro`, `low`, `medium`, `high`, in increasing order), with optional activity overrides. An activity cell can override `model`, `effort`, or both. Merge it with the base cell before you check the pair (`claude-model-router` `lib/config.mjs:473-479,602-609`).
`candidateOrder` lists the model keys exactly once. Within one model, candidates follow neutral effort
order (`none`, `low`, `medium`, `high`, `xhigh`, `max`). Auto considers only configured model/effort pairs.
The default map and explicit ordering are gateway additions. The tier route and activity-override shapes follow `claude-model-router` `lib/config.mjs:6-10,39-44,473-479`.

The loader rejects these catalog faults:

- An unknown key or duplicate alias.
- A fallback on another provider or in another domain.
- A route outside the model list.
- A model without `efforts`.
- A fallback with different `efforts` patch values for any level the primary defines (E9, `experiments/spike/E9.md:62`, E5, `experiments/spike/E5.md:67`, AD-2).
- A model with `requiresOwnHistory: true` when `models` also holds a model of another provider. This static check does not depend on `allowed_models`. Models of the same provider may coexist.

The loader reports each fault with its JSON path. Every level the primary defines must produce equivalent final effort and thinking fields on every eligible primary and fallback deployment. Prove this equivalence with pairwise fixtures. Deployment defaults that pass the fixtures are allowed (`litellm_core_utils/reasoning_effort_capability.py:282-284`). Deployment capability parity is **NOT CHECKED** (E5, `experiments/spike/E5.md:71`).

## 9. Reason codes

`pinned`, `new_ask`, `review`, `late_rating`, `escalation`, `lease_busy`, `conflict_reused`, `lineage_reset`, `no_scope`,
`classifier_unavailable`, `cost_unknown`, `gate_rejected`, `hold`, `keyword`, `pin_model`, `tmp_refit`, `shadow`.

Return one primary reason and count secondary causes internally. A secondary cause is never a reason code. `estimated` is one: a move arm or the stay arm of a proposed Auto pin priced from list prices because the scope has no retained cache observation for that route (§10). Apply this partial precedence:

- `no_scope` over `classifier_unavailable`.
- `lineage_reset` over `new_ask`.
- `shadow` over `gate_rejected` only when the rejection applies to the shadow proposal.

A rejection of the served route is not proposal-only. The hold rule
below applies when a hold changes the preferred route. Other ties are not specified.

Apply §5.4 keyword overrides and explicit tier pins first. The outage rule applies only to a route that needs classifier advice. Advice can be absent at decision time (a missed new-ask `classifier.deadlineMs`, a classifier error, a `classifier.timeoutMs` timeout, or invalid output).
If no valid advice is available, use the current pin's model and effort if the pin passes access and compatibility checks. If that pin is held, apply
the hold rule below from its tier and report `hold`, even if the result is alias passthrough. If there is
no pin or it fails access or compatibility, use the alias default. If section 3 requires thinking repairs, return `model: null`, no fallback, and the required repair ops. Otherwise leave the body unchanged. This rule is for a successful route reply, not a service error or timeout (§5.1). For an outage not handled by the hold rule,
report `classifier_unavailable` unless a higher-priority reason applies. A missed deadline still uses
§7.3 `keep_lease` and later `rate`. Late advice does not change the reply already given. This is not
old-router outage parity: `claude-model-router` tracks consecutive no-advice turns (`lib/policy.mjs:17-31`).

Exclude held models and accounts, then rerun the same engine and gate on the remaining candidates.
Table first tries the held route's same-provider and same-domain one-hop stand-in (`fallbacks`, keyed by
model alias). If it cannot serve, try tiers in order of distance from the chosen tier, stronger first on a tie
(`claude-model-router` `lib/route.mjs:325-327,437-467,846-869`). If a
hold causes reselection or leaves no candidate, return `hold`. If none remains, pass through to the alias
default even if it is held. This fallback does not guarantee success. Legacy table stand-ins
also exclude held routes but do not use this alias-default rule (`claude-model-router` `lib/route.mjs:437-467,835-869`).

Non-Messages requests bypass the adapter unchanged. They make no service call and have no route reply reason.

## 10. Auto engine details

The compatibility gate removes candidates before the cost comparison:

- The history must fit in 0.8 of the candidate's context window.
- A conversation with images needs a model that reads images.
- Only Anthropic Messages is routed in v1. Responses is never routed.
- Inside an open tool loop, use the staged `run` anchor (§7.3), not the last settled pin. Require the `run.d` signature domain and provider and history compatibility with the anchor.
- A provider pair moves only at a new ask. Remove foreign or unknown thinking before the move. Every provider pair in the loaded catalog is allowed by default. An operator may deny a directed pair (`from`, `to`) with the optional service file `--denied-pairs` (below). A denied pair fails the gate. Deny `A→B` and `B→A` as two pairs. A provider that is not in the catalog is not a candidate.
- History ownership. If either the anchor (`run`, else pin, else alias default) or the target has `requiresOwnHistory`, a move between different providers fails the gate. Use the saved `own` for a staged or settled anchor, including a temporary pin. A missing saved flag cannot prove compatibility: reject an explicit cross-provider move with assistant history. A replacement anchor does not replace the saved flag. Apply this to the primary and each fallback. A request with no assistant message has no history, so this rule does not apply. With unknown provenance, section 3 excludes explicit targets and their fallbacks with the flag.
- The candidate must be in `allowed_models`.

Denied pairs. The file is a JSON array of `{"from": <provider>, "to": <provider>}` objects. The names are catalog provider names. The list applies to every tenant. `from` is the recorded provider of `run`, else the recorded provider of the pin, else the provider of the alias default. Use `run` on new asks too, including after a temporary override clears. The parked automatic pin still supplies the Auto policy incumbent, not the move origin when `run` exists. For new asks, save the origin before any route stages. An exact or same-lineage conflict retry uses that saved origin for denied pairs and history ownership, even after pending expiry or hold-driven reselection. A later turn computes its own origin. Never take an existing anchor's provider from the reloaded catalog. After state loss (no `run` anchor and no pin) the writer of the history is unknown. The list cannot protect against the unknown writer. A continuation uses the alias default; a new ask uses the alias default as `from` (section 3). To bar a provider for every origin, remove it from the catalog or from `allowed_models`. If the flag is unset, or the array is empty, no pair is denied. If the flag is set and the file is missing, unreadable or malformed, the service refuses to start. A file is malformed if it has invalid JSON, a duplicate object member, an object without exactly one `from` and one `to`, a duplicate pair, or a name that no loaded catalog has as a provider. A typo must not silently allow every pair. If the service reloads the file, it keeps the last good list and reports the fault.

For both engines, an ordinary model or effort move in an open tool loop needs support at least equal to `inLoopMoveBar`. The bar does not apply to escalation or forced reselection after a hold or gate failure (§9). The Auto reentry exception in §7.3 also applies. These exceptions do not bypass the compatibility gate.

Auto selection uses these rules:

- Candidates: each model × effort pair in the catalog that passes the compatibility gate. An optional base `policy.effortCeiling` excludes efforts above the ceiling from Auto nomination, except for a fresh, pending or headroom escalation search after a failure signature (§7.3). An ordinary decision during a hold or after acknowledgement does not bypass the ceiling. The order is `none`, `low`, `medium`, `high`, `xhigh`, `max`. When unset, there is no ceiling. This does not change Table selection or explicit overrides.
- Requirement: the capability that the rating needs (tier and activity → number, from the catalog).
- Candidate capability: use the configured value for its model, effort and activity. For a missing activity value, use that effort's `default`. If the effort or its `default` is missing, use the rank of the lowest tier whose configured base or activity route names the model (`micro` = 0 through `high` = 3). If no route names it, use 0. The service logs a warning for each fallback. An unrated candidate is not silently excluded. The activity `default` matches `claude-model-router` `lib/auto-engine.mjs:172-180`; the tier fallback differs from its unknown-candidate handling (`lib/auto-engine.mjs:305-326`, `lib/capability-gaps.mjs:1-2,36-50`).
- Requirement shift by mode: `cost` −0.5, `balanced` 0, `quality` +0.5, clamped to 0–3 (`claude-model-router`
  `lib/auto-engine.mjs:9,297`).
- Billing (D63): `billing: credits` bills by the token. An omitted `billing` is equivalent to `credits`. A `billing: plan`
  model uses included subscription quota and needs `models.<alias>.account`. Give models that share quota the same
  account. The billing setting does not change LiteLLM charges, spend records, or access rules.
- Preference: first exclude held, incompatible, and otherwise ineligible routes. For ordinary Auto selection, if both
  billing classes can meet the requirement, use the following rules in order. These do not apply to tier pins, keywords,
  recorded-route reuse or replacement, or escalation searches. With only one qualified billing class, keep the ordinary order.
  - `quality`: at demand 2 or more, keep only routes at least 0.5 above the requirement if any qualify there. In that
    pool, prefer plans if any remain.
  - `balanced`: prefer credits under plan pressure. Plan pressure means an active account hold on a plan route that
    would otherwise qualify. A model hold alone is not plan pressure. Without pressure, at demand 2 or more, use the
    credits at least 1 capability point above the best eligible plan if any meet that gap. Otherwise, prefer plans.
  - `cost`: prefer plans.
- Order: select the lowest estimated USD (§10, "Cross-provider moves") in the remaining qualified pool. On a tie,
  prefer the incumbent, then lower capability, then catalog order (AD-63).
- No candidate meets it: the candidate with the highest capability. Reason `gate_rejected` if none passes the gate,
  then the alias default.
- Unknown cost for a candidate (a missing price): it competes only if no candidate has a known or estimated cost. An estimated cost (below) competes as a known cost. A candidate that no request has served has an estimated cost, not an unknown one. Reason `cost_unknown`.

At unchanged demand, a qualified move from credits to a plan is a preference when the incumbent has known capability
or the classifier supplied a rated tier. A plan-to-credit move can act on plan pressure. A credit-gap or quality-headroom
move must improve capability and pass the upgrade bar with classifier mass above the routed demand (AD-69). Keep the hold, dwell, same-task checkpoint, in-loop support and
cross-provider guards. A held incumbent cannot serve; §9 governs forced reselection. Ordinary changes in demand and
non-preference configuration moves keep their existing move rules. A billing preference at unchanged demand still
needs its guards after a configuration change or engine switch. These preferences follow `claude-model-router` at
`0ede690`, `lib/auto-engine.mjs:296-317,417-431,493-526`; gateway guards still apply, and a credits-only catalog keeps its
existing quality order. No subscription utilization header contributes to plan pressure.

**Adaptive economics (D72).** Apply the following only to a scoped live Auto ordinary new ask
with the option enabled. Do not apply to pins, keywords, reentry, retries, reviews, recovery,
escalation or headroom searches. Keep the existing candidate filters, billing preferences,
capability requirement, cash cap, dwell, mass, margin, vote and upgrade rules. Apply the same
comparison to the holds-ignored probe used to attribute a hold.

1. Use an explicit activity horizon if supplied. Otherwise, for a specific accepted phase, use
   the lower median of that phase's completed counts from §7.3 (sort a copy, take the smaller
   middle value for an even sample). Without a sample use the existing horizon. Use this N
   for the two horizon prices, not for the separate downgrade tax or the first-request cap.
2. Compare the ordinary winning route B with the best eligible effort on the incumbent group A
   in the same qualifying billing pool. Only do so when A is eligible, B is on a different
   group, both models use credits, no eligible plan
   meets the requirement, and the same-group effort meets the requirement. Use existing order and effective
   efforts. Exclude an over-cap effort change. Price an unchanged pair as staying.
3. Require the move away to pay for one cold return to the same-group alternative. The reserve
   is the positive part of that alternative's cold first-request USD minus its steady USD.
   Reprice at current size, time, effective effort and output volume with no cache evidence
   and no proposed-stay discount. This is a stress scenario, not a predicted cache miss.
   With known prices, choose B only if its horizon plus the reserve is strictly below the
   alternative's horizon. On equality choose the same group. An unpriced alternative cannot
   displace a priced winner. If the return price alone is unknown, prefer the known adequate
   same-group alternative and record `cost_unknown`. Do not use partial prices.
4. Apply ordinary move checks to the resulting pair; this comparison never forces a move.
   Report the chosen comparison's unadjusted horizon arms. Never add the reserve to billed
   usage, the cash cap, a tax or a second margin check. Do not add provider calls.

### Table engine

Where this contract is silent, Table follows `claude-model-router` (AD-59–AD-62):

- **Modes.** Besides its §8 policy preset, `cost` and `quality` each change one part of the route. Both start from the configured routes (`lib/modes.mjs:20-66`).
  - In `cost` mode, use the route of the next lower tier if that model costs less per request. Compare cache-read price first, then input price. At `low`, compare with the base `low` route without its activity override. Do not make this model change at `micro` or `high`. If the model does not change, use one configured effort level lower.
  - In `quality` mode, use one configured effort level higher. If that is not available, use the route of the next higher tier. For the model named by the base `micro` tier route, do not promote effort above `high`; if the next supported effort exceeds `high`, keep the configured route. A configured `xhigh` or `max` stays. This replaces the model-specific rule in `claude-model-router` `lib/modes.mjs:37-43`.
  - `balanced` and `micro` keep the configured route.
- **Downgrade landing.** Start at the chosen tier. Stop before the incumbent tier. Use the first tier that passes both checks. The mass at or below the tier must reach `downgradeMass + downgradeSlope × tax / (tax + downgradePivotUsd)`. The trailing streak of votes at or below the tier must reach `downgradeVotes`. `tax` is the move's cache write net of what
  the next `downgradeHorizonTurns` requests save (`lib/policy.mjs:100-128`, `lib/cost.mjs` `downgradeTaxUsd`). A
  same-task downgrade still needs dwell (§7.3), and the cash gate (`cashCapUsd`) still applies.
- **Gate reselection.** If the decided route fails the compatibility gate for a reason other than a hold, try the pinned route first.
  Then try each tier from `micro` up. Serve the first route that passes. The reason
  stays that of the decision. Count the gate as a secondary cause. If none passes, serve the alias default with
  `gate_rejected`. Held routes use §9. The old router also tries the session model after its last route
  (`lib/route.mjs:450-461`). The gateway has no session model (D21).
- **Activity moves.** A move to the activity's route inside the tier follows `lib/activity.mjs:112-135`. During an
  escalation hold, only a stronger route. For a weaker route, require a known, non-positive downgrade tax over `downgradeHorizonTurns` or no measured reply in this lineage. If the move is on the same task, also require dwell to permit it. The unmeasured exception waives only the tax check, not dwell. Any
  other route: only if the activity's mass reaches `upgradeBase + upgradeSlope × tax / (tax + upgradePivotUsd)`
  where `tax` is the switch cost. A cheaper route also needs dwell on the same task. Then the cash gate.

### Cross-provider moves (both engines)

Consider a cross-provider move only on a new ask. A lineage reset or a new scope whose request holds an assistant message has no proof of continuity. A new ask there can make a cross-provider move. Its provenance is unknown, so strip every thinking ordinal. A continuation with no `run` anchor and no pin makes no move (§3). An explicit target that requires its own history is excluded (§3, §8). Apply the compatibility gate, holds and the signature-domain guard. For context fit, use estimated input tokens plus `max_tokens`. This total must be at most 80% of `contextWindow`. A missing required hard capability, such as context window or image support, fails the gate. Missing Auto adequacy values use the fallback above. A pair that is not denied is allowed. E7 results are validation evidence, not admission. The switch tax (cache loss) stays priced for each provider change, so an unmeasured move is not free.

For each arm, estimate USD over `N` requests:

```text
stay = first_request(incumbent, its cache state) + (N - 1) × steady_request(incumbent)
move = first_request(candidate, its cache state) + (N - 1) × steady_request(candidate)
```

Use `activityHorizonRequests` for the accepted activity. If the horizon is unset or unknown, use `downgradeHorizonTurns`. Use catalog prices in USD per million tokens for uncached input (`input`), reads (`cacheRead`) and output (`output`). Apply the provider's declared cache-write multipliers to `input`. Estimate input as the ceiling of one token per four Unicode code points: count projected message text and tool-result text, the full system text and the compact serialized tool definitions (`tools_chars`). Use `system_chars` when present, but never less than the projected system text. Use `tool_result_chars` when present, but never less than the projected tool-result text. If `system_chars` or `tool_result_chars` is missing, use the respective projected text; if `tools_chars` is missing, count zero tool-definition characters. Add `tool_use_chars` and `thinking_chars` once, treating each missing field as zero. Sum all code points before rounding up once. Use the pre-strip total for both arms, including across providers: it can overestimate retained thinking after a strip. Older adapters and omitted thinking can underestimate cost and context. If the rounded token count exceeds the native integer range, saturate it at the largest representable positive value. Exclude image bytes: the projection carries only their type (§5.1), so the sidecar cannot estimate their provider token cost from it. Use this same estimate for context fit. Keep a separate bounded map of output samples from measured successes, keyed by physical model and effort, independently of `cache.effortScope`. Estimate output for each arm in this order. (1) Use its own model and effort sample if present. (2) Otherwise use the newest retained sample from another effort of the same model (breaking equal-time ties by the lexicographically smallest identity), or, for a move arm if none exists, the stay arm's estimate, multiplied by the candidate's `models.<alias>.outputScale.<effort>` divided by the source effort's scale when both are known. (3) Otherwise use `min(max_tokens, policy.outputEstimateTokens)`, multiplied by the candidate scale divided by that model's `high` scale when both are known. An `outputScale` is an optional map from configured efforts to positive numbers. When either scale is missing, leave that estimate unscaled. Compute the stay arm first; use rule (3) only when it has neither an exact sample nor a retained sample from another effort of the same model. With no pin there is no stay arm. The scales are rough proxies for output and thinking volume, not token forecasts. For each arm, apply the catalog price multipliers to uncached input, cache reads and writes, and output. Apply the long-context multiplier if input tokens exceed its threshold. If the pricing time is known, apply the off-peak multiplier outside the configured UTC peak window. If both apply, multiply them together.

Cache identity uses provider, model, deployment and effort scope. With `cache.effortScope: shared`, normalize effort to one value. A change of effort within that identity keeps the cache evidence. With `separate`, each effort has a different identity. For D66's native Claude 5.5 models, `shared` applies only to a request that can use the replay. An eligible replay uses a distinct `per-message` identity, not a top-level effort observation. If the request or its selected fallback cannot use it, price the top-level patch with `separate` identities. A deferred effort proposal that replays the previous control still uses `per-message`. Price output by the effective effort, and compute tax from the arm costs even when they share a cache identity. The Auto effort ceiling also applies to the effective effort for new nominations. Attribute a successful result from the staged primary or fallback using the effort form the decision rendered, even if the configured cache scope changes before settlement. Store its measured output under the actual served group and effort, not under the shared cache identity. A warm estimate needs a served request with a measured cache read within the catalog TTL minus its warm margin. Without that evidence, treat the arm as cold, not as free. For a cold first request, use the larger of ordinary input and cache-write USD. A candidate with no retained observation for its normalized cache identity has no cache evidence. This includes a new scope, evicted entries and unmeasured replies with no prior observation (§7.2). Price its move arm from list prices and count the secondary cause `estimated` (§9). It is not a reason code. The first request is cold. The steady request depends on the effective `cache.mode` (catalog `cache` or `models.<alias>.cache`, §8). With `explicit` or `automatic` and a `cacheRead` price, use the `cacheRead` price. With `disabled`, with no `cacheRead` price, or with an unset mode, assume no cache read: use the `input` price. So an unset mode never makes a move arm unknown and never makes it free. A missing catalog price still makes a credit arm unknown. A proposed Auto pin whose identity has no retained cache observation also prices its stay arm from list prices and counts `estimated`. Treat the selected request as the cold write: price the stay arm's requests by the steady-request rule above. A retained observation takes precedence. Missing catalog prices still make the credit arm unknown. Other stay arms must be known.

A plan arm has known zero incremental USD for its first request, steady requests, and cold cache write, even without
catalog API prices or cache observations. It can consume subscription quota. For either engine, compare zero against
`cashCapUsd` for a plan move and record `move_usd: 0` when the evaluated move arm is a plan. Plan cost is not an
estimate from list prices and does not set `estimated`. A separate unknown credit arm still sets `cost_unknown`.
Unlike the old router's API-rate estimate (`0ede690`, `lib/auto-engine.mjs:254-289,347-350`), this comparison measures
incremental charges, not the value of plan quota.

Compare only the cold cache-write USD, not total first-request USD, with `cashCapUsd` (AD-67). Apply the cap to both known and estimated cold writes. With an eligible pin, an over-cap move keeps the incumbent (`cash-gate`). If only the stay arm exceeds the cap, the ordinary bars decide. With no eligible pin, exclude over-cap explicit candidates before selection. If no eligible route remains, serve the alias default. Use `hold` when a hold caused reselection; otherwise use `gate_rejected` (§9).

If required pricing, usage estimates or cache pricing behavior are unknown, record `cost_unknown`. The exceptions are the move arm of a candidate and the stay arm of a proposed Auto pin with no retained cache observation: the estimate rules above cover their unknown cache evidence and unset cache mode. Only a missing catalog price makes that credit arm unknown. Do not treat unknown values as zero. An unknown stay arm cannot show savings, so a cheaper move is not made. An unknown switch or downgrade tax sets its bar to the maximum, base plus slope (AD-68). With no pin, there is no incumbent and the tax is a known zero. Missing output history alone does not mark `cost_unknown`: use the output estimate order above. A credit target without a catalog price does. If an unknown tax rules out a downgrade landing, record `cost_unknown` regardless of the final route (AD-69). An unknown cost does not prove savings. In Auto, use the candidate ordering above for unknown costs.

When a pin supplies a stay arm, a cheaper candidate must satisfy `stay - move > margin[mode] × stay`. With no pin there is no margin comparison; select using the applicable engine and the cold-write cap. The move arm and, for a proposed Auto pin without cache observations, the stay arm may be estimated as above. The tax and the margin use each arm's first request, including the steady-price exception for that proposed stay arm. The catalog sets `margin` as a fraction in `[0, 1]` for each mode. An omitted margin is zero. A same-task downgrade also needs dwell and a checkpoint (§7). Use the applicable engine's policy and originating mode.

A stronger candidate at or above the incumbent tier must pass the applicable upgrade vote rule (AD-69). Apply it even if the candidate clears the cheaper-arm margin. Never apply this rule to a tier downgrade. Use the trailing eligible streak and directional `massAbove`. Table uses the settled tier. Auto uses raw demand for voting and `routedDemand` for the ordinary physical-upgrade mass bar (`claude-model-router` `lib/auto-engine.mjs:446-447`).

The ordinary bar is `upgradeBase + upgradeSlope × tax / (tax + upgradePivotUsd)`. The tax is the positive part of first-request move USD minus first-request stay USD. `upgradePivotUsd` must be positive (`claude-model-router` `lib/config.mjs:738-741`). Require mass at least equal to the bar. Also require the applicable `upgradeVotes`. Preserve the fresh history, jump and Auto evidence rules in §7. See §8 for cash, vote and dwell defaults.

The compatibility and vote inputs follow `claude-model-router` `lib/route.mjs:152-159,421-431`,
`lib/policy.mjs:80-98,133-169` and `lib/auto-engine.mjs:425-469`. The multi-request USD comparison,
activity horizon, margin and first-request tax estimate are gateway rules, not old-router behavior.

## 11. Fixtures

D73 requires both callback orders, a fragmented clean stop, duplicate callbacks, a confirmed
fallback after primary failure, absent or untrusted stamps, an unlisted served group, billing
without completion, error before and after content, malformed or unterminated frames,
disconnect, replacement and a default-off control. Verify unchanged bytes and no early outcome.
Check the actual served deployment and measured usage in the clean case, not only enqueue counts.

For D72, cover off and explicit-false parity, catalog overrides, scoped phase learning,
odd and even sample counts, an outlier, eviction of the oldest count without mutating other phases,
retry and conflict interleavings, shadow, expiry and lineage reset. Include a switch that
pays for the return, a loss and exact break-even, cheaper same-group effort, no qualified
same-group effort, effective replay, unknown prices, held and over-cap routes, plan preference,
a necessary upgrade and an escalation. Exercise both memory and Redis round trips.

For D71, distinguish tool definitions, assistant tool arguments, visible thinking and tool results in
the same request. Cover Unicode, escaped strings, omitted and redacted thinking, empty and missing
inputs, and older projections. Reject invalid counts (§5.1). Check that changing only the counts
changes neither lineage nor classifier input. For both engines cover the cold-write cap and context
fit at equality and just above, including an eligible incumbent and a no-pin case.

D69 implementation acceptance must cover a no-success streaming sequence that does downgrade when catalog prices are known and the dwell, vote streak and ordinary cost gates are met. A missing-price negative control keeps `cost_unknown`. Also cover a non-streaming success positive control, explicit failure and rejection, stale decisions and concurrent asks. Include the fallback-then-late-failure interleaving in §7.2 and verify that a continuation does not replace the proposal fence. Verify that unknown cost is not treated as a measured cache observation when `vote.m` becomes one. Cover a measured recovery success under each engine: Table sets `vote.m`, an `auto_recovery` entry leaves it unchanged, and a catalog reload between staging and settlement does not change the result.

For each case, `api/fixtures/` holds the projected request, the reply and the expected body after apply. Include these cases:

- New ask, continuation, review pass, escalation and spawn.
- Keyword, pin model, cross-provider move at a new ask and strip with unknown provenance.
- A cross-provider move with no denied pair, and the same move with that directed pair denied. Include a new ask after scope expiry that checks the pair from the alias default.
- A request with neither a session header nor a usable LiteLLM fallback remains `no_scope`. A request with no `user_id` is not routed (section 3).
- A scope with a pin or `run` anchor: no explicit selection changes provider or domain inside an open tool loop. After a reload remaps or removes the recorded model, the loop and denied-pair checks still use the recorded provider. A removed flagged source with assistant history still blocks a cross-provider move, including when an unflagged primary
  staged the request but its flagged fallback served. Test both settled and unsettled success, including pending expiry before reload. Test a denied move from a run-only origin after reload and from a
  temporary route after its pin clears while a different automatic pin remains. An exact new-ask retry after a held
  first target must still honor the original denied pair.
- A classifier timeout on a new ask after state loss: the alias default serves with mandatory thinking strips, not unchanged passthrough.
- A scoped continuation with no scope record (state loss after a cross-provider new ask): it serves the alias default, makes no model or effort move, strips all thinking and removes `/thinking`. It can reach a provider that did not write its history. An exact retry and two later continuations of the recovered loop keep thinking off. A genuine new ask ends recovery, including a replacement at the same count and prefix. A delayed duplicate of the
  recovered continuation at that same count and prefix must reset, not reuse the replacement ask. A retry under a different alias cannot replace the opening route with another provider. Make that retry fail admission, expire the pending entry and retry again. The opening anchor and lineage remain unchanged. Use a target that translates effort into thinking and verify that the final body keeps thinking off. With separate effort caches, verify that the recovered success settles null effort and writes no cache warmth or Auto acknowledgement. A `no_scope` continuation emits neither the strip nor the removal; a `no_scope` new ask cannot move to an unflagged group if only the alias default or its fallback is flagged. The first ask of a conversation (no assistant message) and a new ask after state loss with an assistant message are separate cases. Both can move across providers: the first by the ordinary rules, the second with all thinking stripped and without selecting a flagged explicit target.
- A catalog with any `requiresOwnHistory: true` model and a model of another provider is rejected. Multiple models of the same provider load (§8). Moves to or from the flagged model across providers fail the gate; same-provider moves pass this check. With unknown provenance, flagged explicit targets are excluded, but a flagged alias default may serve with repairs.
- `stream_options`: a target without support fails check 4 when the request carries it or LiteLLM would inject it for the stream. Without either condition, that target remains eligible and the adapter removes `/stream_options`. A supporting target passes this check. The guardrail half still rejects a target with a pipeline.
- Auto plan billing: an adequate plan without API prices has zero incremental cost and wins in cost mode. A hold
  on its account makes balanced mode choose eligible credits and report `hold`.
- Auto capability fallback: missing activity uses the effort's `default`; missing effort or default uses the lowest route tier's rank; an unrouted model uses 0. Each fallback logs a warning. An explicitly rated zero remains zero and does not trigger a fallback.
- Quality mode: the base `micro` route's model stops automatic effort promotion at `high`; configured `xhigh` and `max` remain unchanged.
- A move arm that no request has served: priced as an estimate (the secondary cause `estimated`) with a set and with an unset cache mode, so a cheaper provider can win in a new scope under the default catalog. A cold write over `cashCapUsd` keeps the incumbent (`cash-gate`); with no pin it excludes the explicit candidate. Above-cap total cost with a below-cap cold write passes the cash gate. A missing price gives `cost_unknown`. A new ask with no pin uses the output estimate of §10.
- A `--denied-pairs` file that is missing, malformed (including duplicate `from`), or names an unknown provider: the service refuses to start. A valid file with one pair denies only that directed pair.
- Guard rejection for each check, including an explicit target rejected with mandatory repair ops: the body stays unchanged (D14). Include lineage reset, retry, conflict and each error code.
- A request with no team and with `default_group`, a request with no team and no default, and a present invalid team that does not fall back.
- A routed alias outside `router/*` and a model that is not a routed alias.
  For each catalog target, include a fixture for each neutral level `none` through `max`, or an explicit unsupported list, asserting the final provider body (E5, `experiments/spike/E5.md:67`).
  Include an apply fault after a nested mutation. Assert that the original body is JSON-equal. Assert that the adapter enqueues one `apply_rejected` with null `reject_check`. Assert that it sends no second terminal outcome.

[OpenAPI](../api/openapi.yaml) describes the HTTP boundary. See the [fixture format](../api/fixtures/README.md)
for route and apply cases (including all seven guard checks and both bypass paths), wire errors and shared vectors.
Draft cases state what is missing from the contract. CI checks their shape but does not assert their proposed behavior.
The Go service and the Python adapter run the same fixtures in CI.
