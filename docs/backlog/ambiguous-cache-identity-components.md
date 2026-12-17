---
worth: later
where: src/service/internal/policy/cost.go:49
added: 2026-12-13
---
# Slash-delimited cache identities can collide across provider and model boundaries

A provider `a/b` with gateway model `c` and provider `a` with gateway model `b/c` share the same cache key when deployment and effort match. Observations for one can make the other appear warm. Determine whether deployed naming rules already exclude these collisions before choosing between rejecting ambiguous names and migrating cache identities. Surfaced in D57 review round 1.
