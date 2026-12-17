---
worth: yes
where: src/service/internal/policy/auto_select.go:54
added: 2026-12-13
---
# Auto gives the alias default an incumbent tie-break without a pin

A fresh scope can mark the caller's default effort as incumbent, so at equal prices and with both efforts adequate, a higher-capability default can beat a lower-capability candidate. AD-69 says there is no incumbent without a pin. Preserve the alias default for initialization but require an actual pin for the tie-break. Surfaced in D57 review round 1.
