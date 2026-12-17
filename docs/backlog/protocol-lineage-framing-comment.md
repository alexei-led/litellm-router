---
worth: yes
where: src/service/internal/protocol/protocol.go:24
added: 2026-12-13
---

# Correct protocol lineage framing comment

The package comment calls framing unresolved. Contract §6 requires a compact JSON array, and turn lineage uses that array.
