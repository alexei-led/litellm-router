---
worth: later
where: tests/integration/e2e/evidence.py
added: 2026-12-13
---
# E2E harness: seven evidence-strictness gaps from review round 6

PR #161 merged at `9928e59` with both gates green. The review loop did not converge: each round found new ways a corrupting gateway could pass the harness. Round 6 (revmux archive `feat-e2e-harness/06-after-fix`) left seven major reports, all about harness strictness, none about router behavior:

- First forwarded tool payload sets its own fingerprint (`evidence.py:234`): take synthetic fingerprints from the CLI or pre-gateway fixture.
- Pairing accepts an intervening user message before a tool result (`observe.py:33`).
- A missing router `call_id` silently skips spend correlation (`evidence.py:206`).
- Distinct requests can share one `attempt_id` (`evidence.py:177`).
- Thinking blocks are accepted without a signature (`observe.py:46`).
- Ordinary bare scenarios do not require a `new_ask` opening decision (`run.py:372`).
- The join drops the observer's session hash (`evidence.py:178`).

Open question that settles worth: does the live e2e run rely on any of these checks to accept a release? If yes, fix those before the run; the rest can wait. Full text is in `_briefs/reports/w-e2e-prep.md`.
