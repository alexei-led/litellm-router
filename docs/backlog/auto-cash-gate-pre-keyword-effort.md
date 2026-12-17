---
worth: yes
where: src/service/internal/policy/auto_select.go:160
added: 2026-12-13
---
# Auto can reject a warm keyword-selected effort using the colder base effort price

With an eligible incumbent, a candidate's base effort can exceed the cold-write cap while its `morethink` effort is warm and passes. Auto selects the keyword effort but still checks the base effort's cost and retains the incumbent. Compare the final pair and cost. Surfaced in D57 review round 1.
