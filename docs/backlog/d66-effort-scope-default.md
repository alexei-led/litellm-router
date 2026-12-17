---
worth: yes
where: docs/contract.md (§5.3 "Per-message effort"), docs/guide/operate.md
added: 2026-12-16
---

# Per-message effort is opt-in, so an unset catalog pays a cache rewrite on effort changes

D66 keeps the messages cache across effort changes for native Claude 5.5 only when the catalog sets
`cache.effortScope: shared` (`docs/contract.md`, §5.3 "Per-message effort"). With the field unset, every
effort change goes out as a top-level `output_config.effort` change.

The Stage 3 Sonnet-only balanced proxy run (`results3/L-s1-bal-x`) used `separate`. Its 20
effort-change requests wrote 3.19M cache tokens ($12.77), 82% of all cache writes in the run.
The later `shared` run (`L-s1-bal-d66`, request 38) read 45,683 tokens and wrote 546 at its only
effort change. The `separate` comparison (`L-s1-bal-d70`, request 11) read 14,057 and wrote 13,368.
Different histories and work volumes prevent attributing session savings to D66.
The cache-key cause is inferred from usage (request bodies **NOT CHECKED**).

Open, owner decision: make `shared` the default for eligible Claude 5.5 deployments, or keep opt-in and
add an operate.md warning with this cost. Rollout order in `docs/guide/operate.md` (D66 section) still
applies. A controlled comparison needs identical prefix, effort sequence and timing.
