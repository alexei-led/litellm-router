---
worth: yes
where: src/service/internal/policy/auto_select.go:102
added: 2026-12-13
---
# Auto ranks some unpriced targets ahead of priced targets

`betterTarget` checks adequacy and below-demand capability before checking cost availability. In Auto with demand 3, an unpriced candidate at capability 3 beats an eligible priced candidate at capability 2. Contract §10 admits unpriced candidates only when no eligible priced estimate exists. Keep the highest-capability rule when all eligible costs are unknown. Surfaced in D57 review round 1.
