---
worth: later
added: 2026-12-13
---
# Ask LiteLLM for a public deployment-shaping helper

The adapter replays the installed router defaults and serving deployment metadata to compare the guardrails that
the alias and the candidate would run. Both pinned paths use private LiteLLM machinery with different metadata
precedence. Ask upstream for a documented, side-effect-free helper with a stable return contract, then remove the
private replay after both pinned conformance lanes pass with it. Unknown: whether upstream accepts such a helper.
Filing the upstream issue needs owner approval (outward-facing). Found by w-litellm during D54 (PR #143).
