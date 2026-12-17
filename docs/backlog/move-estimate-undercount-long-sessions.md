---
worth: yes
where: src/service/internal/policy/cost.go:48
added: 2026-12-16
---
# Check the input estimate against measured usage after D71

D71 added assistant tool input and visible thinking counts to the D70 estimate for both cost and
context fit ([contract §§5.1 and 10](../contract.md)). The adapter still omits the underlying
arguments and thinking from the projection.

Before D71, Stage 3 run `L-c3-bal-d70` (router 5995f41) estimated $0.38 for the five-request
move to Opus on turn 22. Request 124 alone wrote 264,511 tokens at $8/M ($2.12), above the
$2 cold-write cap. The five-request estimate is not a forecast of the first write alone.
Request 198 (turn 31) saw 356,606 input-side tokens, mostly reads, not a second cold move.

Open: compare the four-code-points-per-token approximation with measured requests, including
across models and after thinking strips. See [measured input precedence](measured-input-precedence.md).
Do not assume the previous model saw the same history: Haiku reported 158.7k tokens just before
the 264.5k Opus request. Provider tokenization by block, why output history was missing, and the
remaining error after D71 on this trace are **NOT CHECKED**. Any new estimate rule needs owner approval.
