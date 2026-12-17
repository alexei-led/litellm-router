---
worth: yes
where: src/service/internal/turn/turn.go:69
added: 2026-12-13
---

# Remove duplicate spawn preparation

`SpawnAsk` is used only in tests; production prepares spawn text in flow and rating. Move edge coverage to the production path and remove the duplicate.
