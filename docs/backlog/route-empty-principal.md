---
worth: yes
where: src/service/internal/flow/route.go:47
added: 2026-12-13
---
# Reject an empty principal at the sidecar boundary

Contract §3 requires the authenticated user. The adapter already rejects a missing user ID, but the signed route API accepts an empty `identity.principal`. A faulty signed caller can create scopes with the same empty principal and session. Reject an empty principal before catalog or state access, and test that the rejected request writes no state. This behavior predates D51/D52; revmux found it while reviewing PR #139.
