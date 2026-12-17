---
worth: later
where: src/adapter/router_adapter.py, src/service/internal/contractfixtures/vectors_test.go, docs/contract.md §5.1
added: 2026-12-15
---

# Tool-result normalization: missing content and malformed content

Two edges of the §5.1 tool-result normalization are not settled. Both predate D70.

1. **Missing `content`.** §5.1 (`docs/contract.md:339-343`) says what to do with a missing `is_error`, but not with a
   missing `content`. The adapter treats it as an empty string (`router_adapter.py:377`,
   `block.get("content", "")`). The D70 contract review (#197, revmux `codex-only`) reported that the fixture
   reference projection (`contractfixtures/vectors_test.go:176`) does not agree. NOT CHECKED by the manager.
2. **Malformed `content`.** §5.1 says malformed content types fail with `400 invalid_request`. The adapter raises
   `TypeError` in `_normalize_tool_result` (`router_adapter.py:286`) and passes the request through with
   `route_precondition_error` (`router_adapter.py:1522-1523`), so the sidecar never answers 400. The user outcome is
   the same (alias default), but the recorded reason differs from the contract text.

Decide the missing-content rule in §5.1 and align the adapter and the fixture reference. Then either change the
§5.1 sentence to name the adapter passthrough, or route the case to the sidecar. A contract edit needs an owner
decision.
