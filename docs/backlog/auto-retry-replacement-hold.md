---
worth: yes
where: src/service/internal/policy/auto.go:237
added: 2026-12-13
---
# A successful Auto retry can omit the hold that changed its replacement

When the recorded route loses access, a held preferred replacement can make Auto serve a different compatible route without reporting `hold`. AD-87 and AD-91 require comparing the served replacement with the holds-ignored result. The recorded-route hold and no-replacement cases are distinct. Surfaced in D57 review round 2.
