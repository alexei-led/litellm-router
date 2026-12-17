---
worth: yes
where: src/adapter/router_adapter.py:2776
added: 2026-12-13
---

# Check subscription utilization before using proactive plan pressure

D63 uses account holds only. The old router used an active five-hour or seven-day window at 85% or more, and only when it could tie the reading to one Claude plan account (`claude-model-router` `0ede690:lib/costs.mjs:23-43`). Do not apply a Claude reading to a Codex account, or use a stale window.

At LiteLLM `v1.109.0`, `litellm/llms/anthropic/common_utils.py:2457-2471` prefixes provider headers in the Anthropic chat helper. The proxy response-headers hook takes the response object and **request** headers, not the final outbound headers (`litellm/proxy/common_request_processing.py:3127-3159,3465-3493`, `litellm/proxy/utils.py:4543-4595`). The Codex passthrough is a separate path; its allowlist is for upstream request headers (`litellm/proxy/pass_through_endpoints/codex_passthrough_endpoints.py:13-28,52-86`). **NOT CHECKED:** whether the routed Messages response object exposes account-scoped subscription utilization for either configured relay, across success, fallback and streaming. Check those paths with synthetic headers at the pinned version before proposing a contract change. Missing, stale or ambiguous readings must not push requests onto credits.
