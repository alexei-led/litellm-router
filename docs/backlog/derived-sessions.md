---
worth: later
where: docs/contract.md
added: 2026-12-13
---

# Derive scopes for requests without a session ID

Deferred from PR #151. A request with no usable session stays `no_scope`. Do not change that rule until the owner approves the design and the wire and state changes below.

- Add optional `derive_session` on route requests. Default false. The adapter sets true with a null session only when the session is absent, including a LiteLLM-generated fallback; an invalid present ID never opts in. True with a non-null session is invalid.
- The service derives `derived:` plus lowercase SHA-256 of canonical UTF-8 JSON `[tenant, principal, first, system]`. `first` is the projected first user message's text blocks minus tenant harness blocks and `<system-reminder>` spans. No first user message means no scope. `system` is the projected clipped system text array. Set child to `main`. Never log raw texts. A volatile first message or system prompt can change the scope; count churn without logging contents.
- Two conversations can share the key. For derived exact retries, compare a digest of all route-relevant request data, including the final projected message, thinking signature hashes, requested alias and effective mode. Do not reuse an exact retry on prefix hash and count alone. For growth, verify the projected history through the last staged request, including its last message, and require settled reply proof for the next assistant ordinal on every growth, not just the first exchange. A pending route is not reply proof. If evidence is unavailable, reset rather than inheriting the pin or run anchor.
- Bind settled reply proof to the output fingerprint and ordered thinking/redacted-thinking block types and signature hashes. Text/tool IDs alone do not prove signature ownership. Missing or mismatched signature evidence with thinking present fails proof; absent settlement fails proof. Keep digests, not raw strings or signatures. Update the adapter outcome schema and service state together. Keep current behavior for explicit session IDs.
- On failed continuity use the scoped reset rules of §3, including mandatory strip on new asks and thinking-off recovery for unanchored tool loops. Carry recovery through retries and later continuations until a genuine new ask. A new ask can still move across providers under the ordinary gate.
- Fixtures: absent vs invalid session; custom prefix, changing reminder span, embedded 0x1F, no text, no user message; volatile system text; two conversations sharing the initial exchange then diverging, same count with changed final ask or mode, identical visible replies with different thinking signatures, pending vs settled proof, exact retry and two post-reset continuations. Require positive same-conversation proof and unchanged behavior for explicit session IDs.

Separate contract PR first. Update schema, strict decoders, fixtures and consumers in the implementation PR. Measure proof failures and impact on pin, cache and latency before enabling it.
