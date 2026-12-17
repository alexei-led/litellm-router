---
worth: yes
where: docs/architecture.md
added: 2026-12-11
---

# Open design questions

1. The gateway owners decide the amendments in [gateway step 3.4](../gates/README.md#phase-3-gateway-changes-and-shadow).
2. Team-object cache refresh in deployment is **NOT CHECKED** ([E2](../../experiments/spike/E2.md)).
3. Shadow measures the review interval, deadlines and in-loop move bar. The [release checklist](../gates/README.md) owns release-gate limits.
4. Valar behaviour with foreign thinking blocks and Anthropic tool IDs (E7).
5. Effort fields per provider after translation (E5).
6. Output fingerprint on a streamed Messages response in the success callback (E3).
7. Which `thinking.display` values and beta flags each real target accepts is **NOT CHECKED** (E6, `experiments/spike/E6.md:64`). E7 and gateway owners check this; the catalog whole-`thinking` patch and gateway beta allowlist normalize where needed.
8. Whether receipts need a catalog version: see [reload event attribution](reload-event-attribution.md).
