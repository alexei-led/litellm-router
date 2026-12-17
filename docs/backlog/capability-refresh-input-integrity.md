---
worth: later
where: tools/capability/lib/evidence.mjs
added: 2026-12-13
---
# Validate capability refresh inputs before rating new snapshots

The bundled generated ratings did not change, but a later refresh can emit incorrect ratings. Reproduce the following before replacing the bundled snapshots:

- Rank and interpolate a shared single-metric percentile consistently across activities, including close anchors. Use a 20-row Terminal-Bench fixture: Haiku high 16.5, Opus medium 18.5, and GLM high 17. Exact capability 1.25 must round to 1.5 for default, code, debug and ops. Check the separate AA interpolation midpoint too.
- Reject duplicate decoded names in refresh models, identity and benchmark-alias objects; exercise both conflicting orders. Reject duplicate normalized LiveBench headers before score merge.
- Pin measured Arena revisions to canonical identities. Reject conflicting coverage canonical IDs and prove that changing both the baseline and overlay for a deployment cannot attach the old measurement to its successor.
- Validate refreshed provenance and prevent an older overlay from overriding newer declarations. Add shuffled Terminal-Bench dedupe and mixed-confidence tests; document the required effort metadata and why a measured effort may remain unrated.

Found by revmux `feat-capability-evidence/05-final` and `06-confirm`. Do not use newly refreshed scores for catalog rollout until the applicable checks pass.
