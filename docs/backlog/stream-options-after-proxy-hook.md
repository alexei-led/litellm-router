---
worth: yes
added: 2026-12-13
---
# Verify stream options added after the proxy hook

The D57 guard checks the hook body and router/deployment defaults. Downstream paths can add stream options after both: the Messages-to-Chat bridge sets `include_usage` unconditionally on a stream (`v1.109.0:litellm/llms/anthropic/messages/adapters/handler.py:667–671`), and named credential values can fill absent keys (`v1.109.0:litellm/utils.py:768–789,2332–2347`). Verify what reaches the provider on both pins, then define how check 4 should treat translated request fields. Do not block a target just because it uses named credentials, and do not print their contents. Add primary and fallback tests using local stubs. Provider-wire consequences of these downstream paths were not tested in PR #155.
