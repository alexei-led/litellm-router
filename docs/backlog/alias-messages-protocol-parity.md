---
worth: later
where: tools/check-alias-defaults.py
added: 2026-12-15
---

# G0.8 does not compare reasoning metadata that selects the Messages dispatch path

The alias check compares the deployment target, provider overrides and Messages opt-ins, but not
`model_info.supports_reasoning` or `reasoning_effort_levels`. At LiteLLM `v1.113.4` these can decide whether a
request with tools and a bare reasoning effort goes through Chat Completions or Responses for the same model and
provider (`tests/unit/responses/test_responses_api_bridge_flag.py:826-839`;
`litellm/llms/anthropic/messages/adapters/transformation.py:1390-1425`). A passthrough could then use a different API
mode than the routed target. Not a different model or provider; live effect NOT CHECKED. Decide whether G0.8 should
require protocol parity or document the difference. Surfaced in the D68 follow-up review (#192).
