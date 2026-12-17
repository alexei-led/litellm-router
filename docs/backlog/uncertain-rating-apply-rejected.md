---
worth: yes
where: src/adapter/router_adapter.py:1908
added: 2026-12-14
---
# `uncertain` routes after compaction are rejected by adapter check 4

In work session 9cf221b0 (2026-12-14), 10 of 34 decisions selected `claude-haiku-5-5` with no effort after an
`uncertain` rating, and every one ended `apply_rejected` with `reject_check: 4`. Four of the `uncertain` ratings came
right after an auto-compaction. The request then ran unchanged on the `router/auto` default, so the router decision had
no effect and the record does not say why.

Check 4 has several causes in `_target_check`: stream options required but unsupported, a recovery route that does not
keep thinking off (the likely cause, since the requests carried thinking), guardrail coverage, and any exception. The
decision record carries only the check number. Next step: record which check-4 branch fired (a reason code, no request
content), then decide whether an `uncertain` selection should keep the request's thinking state or pick a target that
accepts it.

The outcome and record expose only `reject_check` as an integer or null (`docs/contract.md:243,374`, `api/openapi.yaml:735-750`, `src/service/internal/records/record.go:240`).
