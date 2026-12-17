---
worth: yes
where: tests/integration/e2e/checks.py:190
added: 2026-12-13
---

# Exercise scheduled point checks on a tool result

The review and escalation controls call `check_cross()` but not `check_tools()`, which checks the decision point. Exercise `check_tools()` for both valid points and a `new_ask` rejection.
