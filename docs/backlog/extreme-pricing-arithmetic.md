---
worth: later
where: src/service/internal/policy/cost.go
added: 2026-12-14
---

# Audit extreme pricing arithmetic

Audit remaining overflow, underflow and rounding behavior for extreme but valid prices, scales and multipliers. The manager states that real catalogs do not use these extremes. Check realistic value ranges and impact before expanding the arithmetic. No additional specific defect is asserted.
