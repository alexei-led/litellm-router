---
worth: yes
where: src/service/internal/flow/auto_test.go
added: 2026-12-15
---
# D69 test gaps left after review round 11

Review round 11 of PR #196 (D69 live Auto selection state) found no major issue. It left three test-only gaps:

- The scope-recreation fixture sets `NewAsk` for a `none` turn. Use the production continuation flags
  (`NewAsk=false`, `Continuation=true`).
- No negative control checks that the snapshot fence rejects a changed Table pending entry under the same
  attempt ID. The current test uses an unseen ID only.
- The shadow conflict Flow test checks the confirmed sequence only. Also assert the staged alias-default
  model and the confirmed served model.
