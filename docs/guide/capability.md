# Model capability

A capability score estimates what a model can do at one effort level. It does not predict the result of a specific task or authorize a provider.

[Auto](../contract.md#10-auto-engine-details) uses the first available value:

| Order | Source |
| --- | --- |
| 1 | The activity at the selected effort |
| 2 | `default` at the same effort |
| 3 | The lowest configured route tier that names the model |
| 4 | Zero for an unrouted model |

An explicit zero stops this search.

## Generate and use a proposal

From the repository root with Node.js 24:

```sh
make capability
make check-capability
node tools/capability/check-evidence.mjs --catalog path/to/catalog.json
```

The CLI prints proposed values by catalog alias. It does not change the catalog. It skips unsupported efforts and existing capability maps.

Examine each score in [the evidence file](../../tools/capability/capability.json). Copy only the proposed object to `models.<alias>.capability`. Put activity keys beside `default` under each effort.

## Read the evidence

The [generator](../../tools/capability/lib/evidence.mjs) ranks metrics by source and effort. It combines available metrics by activity and maps them to half steps from 0 to 3. Tied or reversed calibration anchors give no rating. An unmeasured effort stays blank.

All bundled scores have low confidence. The calibration uses fallback estimates. The `review` and `docs` scores use proxy metrics. Confidence is not a probability.

### Declared values in the example catalogs

The [personal](../../deploy/personal/personal.example.json) and [work](../../deploy/personal/work.example.json) examples route Claude Opus 5.6 and Sonnet 5.6, and the personal one routes `deepseek-flash`. The bundled evidence has no rating for these names, so they declare no capability map. Auto takes the lowest configured route tier that names each model: Opus 5.6 counts as 3, Sonnet 5.6 as 2 and `deepseek-flash` as 1, at every effort. These are declared policy values, not measurements. To declare others, set `models.<alias>.capability`.

DeepSeek serves each new build as `deepseek-flash`, so no bundled rating applies to that name. The 1017 ratings apply only to IDs that name the 1017 build, such as `deepseek-ai/DeepSeek-V4.1-Flash-1017`. A catalog that already declares a map keeps it.

### December 14 example catalog backfill

This backfill does not change the bundled generator or the [Auto fallback rules](../contract.md#10-auto-engine-details). Its anchors are the existing ratings in both catalogs at commit `0ab2460`. It covers Sonnet 5.5, which the examples no longer route. For Sonnet `default` and `code`, the `high` 2 and `xhigh` 1.5 anchors invert across efforts. Pool them to 1.75 and round to 2 for `xhigh`; this is a monotonicity adjustment, not a new measurement. Omit the Sonnet `xhigh` `docs` rating of 1.5: it is below `high`’s effective `default` 2. `xhigh` then uses its own `default` 2; neither value is a docs measurement.

Use revision-checked scores from the November 22 LMArena and Terminal-Bench snapshots and the [prior activity weights](https://github.com/alexei-led/claude-router/blob/0ede6902c041ef8fc990476f229f21af667d43db/scripts/check-evidence.mjs#L49-L120). Take the midrank percentile for each metric and effort among the source's reference rows: all LMArena groups or the Terminal-Bench rows marked `reference`, deduplicated by model and effort. For [Snorkel Terminal-Bench 4.0](https://snorkel.ai/leaderboard/terminal-bench-4-0/) (accessed December 14, 2026), use the 25 `max` rows as a separate population. Average the two Terminal-Bench percentiles when both versions measure a model at `max`; do not mix raw scores across versions. Take the weighted mean of available metric percentiles per activity. Do not substitute another model revision or effort.

Fit each activity separately by least-squares isotonic regression. Count identical model/effort/rating anchors once. Pool equal composites, then adjacent blocks with decreasing means. Use the last block whose minimum composite does not exceed the input. Use the nearest endpoint outside the measured range and mark it low confidence. Round to a half step and clamp to 0–3. If fewer than three distinct ratings anchor a measured activity, use the same effort's `default`. Leave cells without evidence blank.

Personal `gpt-6-luna` at `max` scored 16.4% with Codex on Terminal-Bench 4.0. Two `max` results are lower and one ties, so the composite is `(2 + 0.5) / 25 = 0.1` for each supported activity below. All four values are low confidence: one terminal benchmark and below the observed anchor range.

| Activity | First fitted block: anchor ratings | Block mean | Catalog rating |
| --- | --- | --- | --- |
| `default` | Haiku high 1, GLM Flash max 0.5 | 0.75 | 1 |
| `code` | Haiku high 1, DeepSeek Flash max 1, GLM Flash max 0.5 | 5/6 | 1 |
| `debug` | Haiku high 1, GLM Flash max 0.5 | 0.75 | 1 |
| `ops` | GLM-5.3 max 1, GLM Flash max 0.5 | 0.75 | 1 |

The work catalog has no Luna entry. Sol's bundled Terminal-Bench result is for `max`, not a configured Sol effort. No qualifying result was confirmed for Astra or GLM-5.4. The unversioned DeepSeek V4 Flash WebDev row is not evidence for the configured V4.1 Flash revision.

### Work profile exception: Valar (D62)

For a rated Valar `max` effort in the [work catalog](../../deploy/personal/work.example.json), apply these manual estimates to each activity and `default`:

| Effort | Score for SSO and key deployments |
| --- | --- |
| `max` | Published score |
| `high` | Subtract 0.5, with a minimum of 0. |
| `low` | Subtract 1.0, with a minimum of 0. |

Keep Valar prices unchanged. Lower efforts are **NOT CHECKED**. Replace estimates with graded probes when available. D62 limits these estimates to Valar deployments in the work profile; the corresponding personal lower efforts remain unrated. Per D67, Kimi K3.1 Pro fast uses the same ratings as Kimi K3.1 Pro, including these lower-effort estimates.

## Refresh a source

1. Match the exact model revision and aliases to the [identity inventory](../../tools/capability/data/2026-12-13/identities.json).
2. For a new revision, omit the capability map until evidence exists.
3. Save public rows in a dated directory under `tools/capability/data/`.
4. Record the source URL, date, redistribution license and known effort.
5. Update the snapshot date for that source in the generator.
6. For Arena, add the exact display label without the effort suffix to `ARENA_REVISIONS`.
7. Update [report efforts](../../tools/capability/report-efforts.json).
8. Regenerate the proposal and examine the report:

```sh
make capability
make check-capability
node tools/capability/check-evidence.mjs --report tools/capability/report-efforts.json
```

Do not infer identity from `-fast` or `-latest`. The [documented GLM alias](https://github.com/alexei-led/claude-router/blob/f85dbbbaa318d63bd6763dd65bf47a95a0469da1/docs/providers.md#where-a-models-capability-comes-from) is specific to `zai-org/GLM-5.3-fast`. D67 also assigns Kimi fast the same ratings as Kimi. Shared scores do not imply equal deployment behavior.

### Private evidence

Use licensed data or an approved probe budget. The [importer](../../tools/capability/private-evidence.mjs) makes no model calls. Use new output files outside the repository. Never commit or redistribute them.

```sh
node tools/capability/private-evidence.mjs aa "$HOME/private/aa-rows.json" "$HOME/private/aa-review.json"
node tools/capability/private-evidence.mjs probe "$HOME/private/probes.json" "$HOME/private/probe-review.json"
```

Artificial Analysis accepts rows or an object with `data`. Each index requires ascending policy anchors. Probe input requires `rows` with `model`, `effort`, `activity`, `tier` and `passed`. Unknown models, missing efforts and ungraded attempts contribute nothing.

## Bundled results

The table shows only rated rows at the [report efforts](../../tools/capability/report-efforts.json). A dot means no measurement, not zero. For example, at demand 2, Kimi meets the code requirement and GLM meets the plan requirement.

| Model                | Effort | default | code | debug | explore | plan | review | ops | docs | Confidence |
| -------------------- | ------ | ------- | ---- | ----- | ------- | ---- | ------ | --- | ---- | ---------- |
| `claude-haiku-5-5`   | high   | 1       | 1    | 1     | 1       | 1    | 1      | 1   | 1    | low        |
| `claude-sonnet-5-5`  | high   | 2       | 2    | 2     | 1.5     | 1.5  | 1.5    | 1   | ·    | low        |
| `glm-5.3`            | max    | 1       | 1.5  | 1.5   | 2       | 2    | 1.5    | 1   | 2    | low        |
| `glm-5.3-flash`      | max    | 0.5     | 0.5  | 0.5   | ·       | ·    | ·      | 0.5 | ·    | low        |
| `kimi-k3.1-pro`      | max    | 1.5     | 2    | 2     | 1       | 1    | 1      | 2   | 0.5  | low        |

Terminal-Bench and LMArena use November 22 snapshots. The December 13 refresh added models.dev metadata and [LiveBench](https://livebench.ai/) release `20261106` ([CC BY 4.0](https://creativecommons.org/licenses/by/4.0/), normalized line endings). LiveBench scores apply to models, not individual efforts.
