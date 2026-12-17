---
worth: yes
where: src/service/internal/policy/cost.go:45
added: 2026-12-15
---

# Stage 3: excessive model changes before D69

In the Stage 3 benchmark (router-experiment `results3/`), the same three-Claude catalog in balanced mode
switched models 24 times in 40 turns on the LiteLLM path (L-c3-bal-x) and 4 times on the extension
(X-c3-bal-x). The cold-cache cost of those switches was $13.68 against $0.66. Session totals were $26.83
against $18.25. The cost-mode pair shows the same pattern: 24 switches against 4, $7.63 against $1.88 in
switches. With a single model and no switches (DeepSeek only), the two paths cost the same: $0.46 against
$0.47. Stage 2 repeats the pattern: 23 switches against 4.

## Root cause (fixed by D69)

The original benchmark streamed all requests. Billing alone did not confirm completion, so the
previous success-only policy never installed its pin, votes or dwell. Each new ask used the
forced path, bypassing ordinary move checks. Live Auto now installs proposals at selection.
Only confirmed outcomes provide measured cache and output observations. D73 supports opt-in
native stream confirmation for verified groups ([contract §§4 and 7.3](../contract.md)).

Evidence: a replay of the pre-D69 sidecar code against the recorded inputs reproduces 218 of 218 L-c3-bal-x
and 162 of 162 L-c3-cost-x model choices. With settlement on, the same replay gives 3 switches (about
$2.0–2.5) for L-c3-bal-x and 3 switches (about $0.8–0.9) for L-c3-cost-x. These are estimates with the
transcript held fixed, not measurements.

The full RCA is in `litellm-model-router.worktrees/_briefs/reports/rca-overswitch/`.
The following hypotheses describe the original implementation, not the current policy.

## Hypotheses from the first grep pass

| #   | Hypothesis                                                             | Verdict                                                                                                                             |
| --- | ---------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| H1  | Dwell counts requests, not turns                                       | Refuted. Dwell is never counted, because settle never runs. Both implementations count requests.                                    |
| H2  | Switch tax ignores the return trip and is zero without a pin           | Partly true. The tax is zero without a pin, but the `forced` path does not read it. Neither implementation prices the return trip.  |
| H3  | `flow/route.go:72-74` never sets `CompletedSince` or `Progress`        | True, but not the cause here. After D69 it will keep same-task downgrades held (`start.go:30`). Check it in the D69 implementation. |
| H4  | Reentry and same-route adoption skip the gates (`contract.md:973-974`) | Refuted. That path needs a settled fallback, which never exists.                                                                    |

## Input sizing (D70 and D71)

D70 counts normalized tool results before clipping. D71 also counts assistant tool arguments
and visible thinking. [Calibration against measured usage](move-estimate-undercount-long-sessions.md)
remains open. The D72 return premium is a scenario, not measured switch cost.

## NOT CHECKED

- Why all 41 L-arm review decisions came back without a rating, while the extension upgraded on reviews.
- Why the full-size-context replay never reached Opus in balanced mode.
- Whether the extension's cost preset `minDwellRequests: 4` overrides the explicit 8 in the X cost config.
- In the Sonnet-only pair (no model switches), the proxy changed effort 20 times against 2 and cost $30.70
  against $9.36. Whether an effort change invalidates the prompt cache was not checked.
