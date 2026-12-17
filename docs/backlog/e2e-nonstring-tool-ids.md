---
worth: yes
where: tests/integration/e2e/observe.py:52
added: 2026-12-13
---

# Reject non-string forwarded tool IDs

A tool-use ID and matching tool-result ID can both be rewritten to the same integer. They pair but emit no ID hash, so the compaction check sees an allowed omission instead of a malformed replacement. Require nonempty string IDs on both blocks and add a control with a matching numeric pair.
