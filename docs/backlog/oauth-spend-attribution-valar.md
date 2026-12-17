---
worth: later
where: src/adapter/router_adapter.py:1291
added: 2026-12-13
---
# OAuth spend attribution after a Valar move

A Valar hop can inherit LiteLLM's `used_client_oauth_token` spend metadata even though the adapter stripped the
credential. Evaluate clearing the flag for non-Claude native-Messages deployments and add a synthetic
Claude-positive/Valar-negative spend fixture. Surfaced in the #150 review (round 3, minor). It does not imply a
credential escaped. Upstream at v1.109.0: `litellm/proxy/litellm_pre_call_utils.py:2804,4469-4473,4510`,
`litellm/proxy/spend_tracking/spend_tracking_utils.py:860-862`. Open question that settles the value: whether
spend reports for the work tenant attribute Valar cost to the Claude OAuth subscription in practice (check in e2e).
