# Contract fixtures

Go and Python load every fixture without a gateway or provider. Only this README can use a format other than JSON. Use only synthetic bodies, model groups, deployment IDs and signing keys.

## Add a case

1. Select a case from [contract §11](../../docs/contract.md#11-fixtures).
2. Use the [fixture schema](../fixture-format.json) for the file format and required paths (`x-required-fixtures`).
3. Use [OpenAPI](../openapi.yaml) for wire bodies. Each error code needs a route error case.

If the contract does not determine the result, set `status` to `"draft"`. Describe the missing rule in `blocked_by`. Both suites still validate the format. The adapter skips draft route cases, and the HTTP reference skips draft response comparisons.

### Route cases

Each `route/<name>.json` describes one request. Cite the applicable contract sections in `refs`.

| Field | Meaning or default |
| --- | --- |
| `given.catalog` | An inline catalog or a JSON path relative to the case file. The path must stay inside `api/fixtures/`. |
| `given.classifier` | A rating, `timeout`, `error` or `null` for no result. A rating includes tier probabilities in `p` and can include `continuation`. |
| `given.now_ms` | A fixed clock in Unix milliseconds. |
| `given.adapter.routed_aliases` | An explicit list replaces the default `router/` prefix rule. |
| `input.body` | The original hook body. `input.call_type` defaults to `anthropic_messages`. |
| `input.identity.group` | The LiteLLM team ID. `null` means no team. An empty string is invalid and cannot use the default. |
| `expect.projection` | The exact route request. For no team, `identity.group` uses `given.adapter.default_group` or `""` if absent. |
| `expect.reply` | The `200` body or an error with only `status` and `error`. |
| `expect.applied` | The parsed provider body. `unchanged` compares it with the control without the adapter. |
| `expect.reject_check` | The first guard that rejects the reply, or `null` if none does. |
| `expect.classifier_prompt` | The joined classifier input for a spawn request. |

Without a service call, `expect.projection` and `expect.reply` must be `null` and `expect.applied` must be `unchanged`.

With `given.reply_stub: true`, the adapter receives `expect.reply` as input. HTTP errors and [guard 5](route/guard-5.json) require this stub. The wire schema must reject the guard 5 reply. CI then replaces only `/temperature` with `/thinking` and requires the reply to pass.

`given.guard` supplies lookup results. `given.apply_fault: after_patch` raises an error before the adapter returns the patched copy. `expect.outcome` and `expect.outcome_count` can assert one outcome.

The [default catalog](catalog.json) permits only `low` for `route-small`, `high` for `route-big` and `medium` for `route-other`. It permits no fallback pair. [Guard 7](route/guard-7.json) deliberately uses an invalid fallback.

The schema loaders do not select routes. The [Go policy test](../../src/service/internal/policy/fixture_test.go) skips stub replies, replies without decisions, conflict reuse, shadow and lineage reset. It also skips cases with no initial state where the patch removes `/thinking`.

### State and policy cases

Use concrete [§7.2 scope fields](../../docs/contract.md#72-scope-record-fields), not matchers.

| Snapshot | What it represents |
| --- | --- |
| `given.state` | The committed record before the request, or `null` for no record. Omit fields that do not apply. |
| `given.commit_conflict` | Only the fields that change after the first `begin`. |
| `expect.state_after` | Selected top-level fields immediately after the decision, before a delayed classifier callback or outcome. `null` omits the assertion. |
| [auto-snapshot.json](auto-snapshot.json) | The root filename selects the schema and shared snapshot checks only, not Auto policy. |

Each selected nested object must match exactly. For example, a `rate` object without `due` requires that field to be absent (AD-18).

A fixture cannot order multiple settlements. For AD-24, use a state script for each delivery order of two outcomes. Compare the vote cap fold after settlement. Loaders can only determine whether the committed list already meets its caps.

For a [mock provider move](route/cross-provider-new-ask.json), supply normalized first-request and horizon costs in USD and an input-token estimate in `given.move_cost`. The required `denied_pair` flag blocks the directed move when `true`. The optional `margin` must match the catalog margin for the mode. Without a catalog margin, the value is zero. Put effort-specific output samples in `given.state.output` and derive mock costs using the fallback order in contract §10, not classifier text. These cases do not establish eligibility for real provider pairs.

### HTTP cases

In `http/<name>.json`, use `request.body` for exact UTF-8 text, even for malformed JSON. For an oversized body, set `request.body_size` to a byte count greater than the endpoint limit. The reference uses that many ASCII spaces. The size check precedes JSON parsing.

`key` and `previous_key` supply the current and optional previous signing keys. `now_ms` sets the service clock in Unix milliseconds. With `replay: true`, the reference processes the same request twice and compares only the second response with `expect`. `redis: down` simulates a store failure.

The reference covers schemas, signatures, receipt validity and validation order, not HTTP transport or state changes.

### Shared vectors

Each file in [vectors/](vectors/) uses named `input` and `expect` pairs except `route-reply.json` and `late-ask-conflict.json`.

| File | Convention |
| --- | --- |
| `scope.json` | Input precedes the default child assignment. A `null` session produces no key. |
| `fingerprint.json` | Input contains output blocks for the [§7.4 fingerprint](../../docs/contract.md#74-provenance-fingerprint). |
| `projection.json` | `null` means malformed content. Oversized tool results retain the first and last 4000 Unicode code points. Thinking uses `signature_sha256` even for redacted `data` without a signature. |
| `receipt.json` | `null` means rejection. A decimal string preserves all 64 bits of `seq` in a decoded receipt. |
| `patch.json` | `true` means that the schema accepts the patch. |
| `late-ask-conflict.json` | Each case names an interleaving and specifies whether to retain late advice. |
| `route-reply.json` | Each case changes one field of a valid `base`. The wire schema must reject each result. |

## Matchers

A matcher replaces an entire expected string. The loaders reserve strings that match `^<[A-Za-z0-9_-]+>$` and reject unknown matchers. All other strings are literal. Object keys must match exactly. Arrays must match in length and order.

| Matcher | Permitted value |
| --- | --- |
| `<uuid7>` | A version 7 UUID with the RFC variant |
| `<receipt>` | 122–291 unpadded base64url characters, without a MAC check |
| `<ts>` | Unix milliseconds as an unsigned 64-bit integer |
| `<sha256>` | A digest of 64 lowercase hexadecimal characters |
| `<any>` | All JSON values, including `null`. The key must exist. |

For wire schema checks, CI substitutes example values. It uses `null` for `<any>`. Do not use `<any>` where the schema prohibits `null`.

The outcome must contain the receipt from the reply. Two `<receipt>` matchers do not require equal values. [no-scope.json](route/no-scope.json) uses the exact receipt for its projected `attempt_id` and the synthetic key from the [stateless vector](vectors/receipt.json).

## Local checks

Use [`make test-go` and `make test-py`](../../CONTRIBUTING.md#checks) from the repository root. Use only a disposable loopback Redis database 15.
