---
worth: later
where: src/adapter/tests/test_adapter_guardrails.py
added: 2026-12-13
---

# A request without the original Messages snapshot still asks for a route

Without `proxy_server_request.body`, the adapter asks the sidecar for a route and then rejects the apply
(`test_missing_original_policy_selection_rejects_rewrite`). The route call is wasted. Unknown: whether contract §4
should require an early no-route result for this per-request absence. If yes, add a positive control and a
no-sidecar regression. Found by w-litellm during D54 (PR #143).
