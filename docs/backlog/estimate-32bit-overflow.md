---
worth: later
where: src/service/internal/policy/cost.go
added: 2026-12-13
---

# Avoid int overflow in the input estimate on 32-bit builds

On 32-bit builds the sum of valid maximum input-size fields (`tools_chars`, `system_chars`, text) can overflow `int` and understate cost and context. Published amd64 and arm64 builds are unaffected. D70 (#198) moved the accumulator to `int64` and added a maximum-size regression test, so the overflow itself is fixed in code. Open: whether 32-bit builds are supported at all; if so, run the tests on a 32-bit target. Found in #167 review.
