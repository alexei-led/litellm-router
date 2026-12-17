---
worth: yes
where: src/service/internal/policy/cost.go:124
added: 2026-12-13
---
# Automatic cache pricing ignores declared write multipliers

An automatic cache with a declared 3× multiplier and $1 input is priced as a $1 cold write instead of $3, which passes a $2 cap. Apply declared multipliers to automatic mode without inheriting explicit-mode defaults as provider declarations. Surfaced in D57 review round 2.
