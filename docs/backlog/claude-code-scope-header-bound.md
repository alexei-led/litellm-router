---
worth: later
where: src/adapter/router_adapter.py
added: 2026-12-12
---

# Claude Code session headers have no length or separator check

Contract §3 bounds only the LiteLLM fallback IDs (1 to 256 UTF-8 bytes, no 0x1F, `main` reserved; D43, D49). The `X-Claude-Code-Session-Id` and `X-Claude-Code-Agent-Id` headers keep the old behavior: any non-empty value goes to the sidecar, and a value with 0x1F gets `400 invalid_request`, so the request passes through on the alias default.

Applying one bound to both sources would make a malformed Claude Code header stateless (`no_scope`) instead of a passthrough. That is a contract behavior change. Unknown that settles it: whether the owner wants one rule for all session sources. Raised by w-arch during PR 12 (#115).
