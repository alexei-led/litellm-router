---
worth: yes
where: tests/integration/e2e/checks.py:97
added: 2026-12-13
---

# Check an SSE error before the terminal event

The SSE error test sends the error after the terminal event, where the parser rejects any data. Add an error before `message_stop` and check that the complete stream is still rejected.
