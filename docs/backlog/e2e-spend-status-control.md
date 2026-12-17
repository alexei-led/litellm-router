---
worth: yes
where: tests/integration/e2e/checks.py:298
added: 2026-12-13
---

# Fail the spend control on status alone

The failed spend row currently collides with an already joined decision before the status check. Add a control that changes only the status on one otherwise valid row.
