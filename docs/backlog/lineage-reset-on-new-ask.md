---
worth: yes
added: 2026-12-13
---
# Unexplained `lineage_reset` on ordinary new asks

In one live session (2026-12-13, explore 18:27:48 and code 18:28:09) two ordinary new asks logged `lineage_reset`
with no `/compact`. A reset drops the pin and `run`. Side requests use their own scopes (Redis `lin` shows `c=2`), so a
shared scope is not the cause. Next step: capture the projected message roles and count (no text) at ingress for one
session and compare the prefix hash inputs between consecutive asks (`src/service/internal/turn/lineage.go`,
`src/service/internal/state/begin.go`).
