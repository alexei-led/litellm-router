---
worth: later
where: src/service/internal/turn/turn.go
added: 2026-12-13
---
# Deferred review findings from the trailing system message fix (#163)

Review rounds on #163 left these minor findings open: capture malformed ingress without interfering with the request;
reject invalid role markers; add a non-identity projection control; define Auto observation boundaries for system
history; bound the trailing-system scan work deterministically; add a negative production spawn control. Open
question: which, if any, are worth a test-only PR.
