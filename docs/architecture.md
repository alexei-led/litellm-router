# How a turn gets routed

The [Go sidecar](../src/service/) proposes a provider, model and effort for each turn. The [Python adapter](../src/adapter/router_adapter.py) decides whether LiteLLM can use that route. Only LiteLLM calls the provider for the client.

## One request

![The adapter sends selected fields to the sidecar, examines the proposed route and reports the provider result.](img/request-flow.svg)

The adapter sends a signed request to [`/v1/route`](../api/openapi.yaml). It applies changes to a copy only after access, budget, guardrail and compatibility checks pass.

| Event | Report |
| --- | --- |
| A deployment attempt fails | `/v1/attempt` identifies the failed hop. |
| The request ends with a known result | `/v1/outcome` uses the signed receipt to identify the decision. |

## Catalog

Each tenant has a [catalog](contract.md#8-configuration) of models, prices, effort levels and fallback rules. Table selects a route by tier and activity. [Auto](contract.md#10-auto-engine-details) compares eligible model and effort pairs by capability, billing preference and cost.

## Rollout states

[Rollout](guide/operate.md#rollout) controls which route serves. In shadow mode, state follows the served route. A proposal alone cannot show actual savings or answer quality.

## State

A [scope](contract.md#3-identity-and-scope) identifies a session and agent within an authenticated identity. Redis shares state across replicas. Without a scope, the sidecar cannot save a route for later turns.

Live Auto pins the selected route before the provider replies. This lets streamed requests build votes and dwell even without a success outcome. A matching failure or adapter rejection removes the unconfirmed pin. Success confirms the served route, including a fallback. Table pins only on success.

A tool continuation can reuse the pin without a classifier call. A distinct live Auto continuation that reuses the pin needs a Commit after Begin to count dwell: Flow checks the route and effective effort before the versioned write, so a provisional route cannot count. If a dwell-only Commit conflicts, the sidecar retries once only if the same staged attempt, sequence, lineage and route still hold. If the checks no longer match or the second Commit conflicts, the staged route still serves without a dwell increment. A store command error still returns HTTP 503. Cache and output observations and [late advice](guide/operate.md#route-deadline) require successful settlement.

![At a new ask the router can remove incompatible thinking blocks. An open tool loop stays in its signature domain.](img/thinking-move.svg)

Scope expiry does not turn a tool continuation into a new ask. See [turn detection](contract.md#6-turn-detection-anthropic-messages) and [provenance](contract.md#74-provenance-fingerprint).

## Faults and fallbacks

Before the response opens, LiteLLM can try one fallback. Both targets must accept the same prepared body and share a provider and signature domain.

### Fault table

| Condition | Result |
| --- | --- |
| Sidecar timeout, adapter exception or scoped Redis error | The adapter keeps the original request and counts `unverified_alias_passthrough`. |
| Classifier unavailable | The sidecar prefers an eligible pin, then the alias default. |
| Provider rejects unchanged history | The client can receive HTTP 400. |
| Lost outcome | The pending entry expires without confirmation. |
| Stream error after content | Billing success cannot settle the pin. Production terminal delivery is **NOT CHECKED** ([E11](../experiments/spike/E11.md)). |

## Security

[Gateway authentication](contract.md#2-preconditions-on-the-gateway) supplies identity. The adapter signs sidecar requests with HMAC and excludes raw headers and credentials. Only [approved classifiers](gates/G2.md) can receive bounded text. Masking cannot remove all sensitive information.

## Deployment target

Deployments must satisfy the [gateway preconditions](contract.md#2-preconditions-on-the-gateway) and complete the [production gates](gates/README.md#phase-3-gateway-changes-and-shadow).
