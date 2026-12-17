---
worth: yes
where: tests/integration/e2e/checks.py:352
added: 2026-12-14
---
# Reject a cross-provider round trip with no move

The no-move control also changes the final provider, so it fails even if the middle leg no longer has to move. Use three legs on the initial provider to isolate the missing move. Keep the positive round trip and the missing-return case. Surfaced by the wave B test cleanup (#175).
