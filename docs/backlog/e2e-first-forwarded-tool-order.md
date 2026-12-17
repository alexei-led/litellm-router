---
worth: yes
where: tests/integration/e2e/run.py:120
added: 2026-12-13
---

# Compare tool order on the first forwarding

The CLI checks keep new tool IDs in a set. A reversed batch on the first forward becomes the baseline for later requests. Keep CLI tool-use order per owner and compare it to the new provider-bound suffix; tool results may finish out of order. Two round-5 minor reports cover this same gap.
