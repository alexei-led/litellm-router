# Stage 3 request replay

Inspect recorded work and the first request on **both** legs of a model or effort change. This is descriptive analysis, not a simulation of alternative routes. It needs only Python's standard library. From the repository root:

```sh
uv run --offline --no-project python -B -m unittest discover -s experiments/adaptive
uv run --offline --no-project python -B experiments/adaptive/replay.py \
  /path/to/results3/L-c3-bal-d70b.requests.jsonl
```

Pass one or more **sanitized** `*.requests.jsonl` files, one complete arm per file. The JSON array on stdout follows argument order. Files are never stitched together. Keep inputs outside the checkout; no prompts, request IDs, absolute timestamps or error bodies are needed or emitted. Arm, served model and effort must already be public labels. No network, Redis, catalog, credentials or turn summaries are used.

## Read the report

- `main` includes failed main requests. Compare `requests`, `priced`, `priced_output_tokens` and `known_model_usd` together: different arms may perform very different amounts of work. Background rows are counted separately and excluded. A failure or missing served model breaks the transition history.
- `model` uses changes of `served_model`, even if effort also changes. `effort_only` compares known `effort` values within a single model run; unknown effort breaks that comparison. Effort is the recorded label, not proof of outbound controls. Neither dimension identifies a deployment or cache key.
- Each `windows` entry starts on the first B after A. `target_requests` counts consecutive B requests, including that first one. A direct return to A adds `return`; A→B→C→A does not qualify. A→B→A→B has two overlapping reversals. Each return is also the next entry, so **sum entries only** (as the summaries do). No return means none observed before the next change, break or end of file.
- Each leg reports the destination request's tokens and USD by class. `gap_ms` is its start minus the preceding main request's end. `away_ms` spans the last A end to the returning A start, including work on B. Negative means overlap, null means missing end time. Elapsed time alone does not establish a cache hit.
- `input_write_usd` is gross uncached input plus cache writes from `cost.usd_by_class`, **not** `cold_usd`, total request cost, or incremental switch cost. Reads and output count toward `cost.usd`. `known_*` sums available observations only (null if none on a nonempty group). Check `missing_usage`, `unpriced`, `missing_input_write_usd` and `zero_usd` separately. A class total is null if any row lacks that class. `priced_output_tokens` needs usage on every priced row. No classifier or other missing charges are inferred.
- `remaining_in_turn_by_point`, when present, describes the number of observed main requests left in the recorded turn **including** the current request. Samples are per request, not independent tasks. Only recorded `proxy.point` or `router.kind` supplies the grouping; benchmark `turns.phase` is not a classifier. There is no task-activity signal in the example. Do not use these retrospective horizons at selection time.

`seq` must start at 1 and be contiguous. Main rows require nondecreasing `turn` and `start_ms`, nullable `served_model` and `error`. If present, `cost.tokens` needs nonnegative integer `input`, `cache_read`, `cache_write`, `output`; prices must be finite and nonnegative. Malformed input aborts the batch with exit 2 rather than silently bridging missing requests.

Recorded USD is priced model work, not a bill, causal savings, or evidence of equal quality. See [contract §§5.1–5.2 and 10](../../docs/contract.md), [architecture: rollout and state](../../docs/architecture.md#rollout-states), [D66 and D69](../../docs/team/board.md) and the [paired evaluation gate](../../docs/gates/README.md#phase-4-paired-evaluation-then-live).

## Predict the number of requests in an ask

[forecast.py](forecast.py) reproduces the [AD-100 comparison](../../docs/team/board.md) on **one complete, sanitized live Auto trace** per invocation. Supply the matching decision export, not the benchmark's task labels.

```sh
uv run --offline --no-project python -B experiments/adaptive/forecast.py \
  /path/to/arm.requests.jsonl /path/to/decisions.jsonl --tenant example
```

The tool joins each main request to one decision by tenant and decision ID. It rejects mixed scopes, missing matches, repeated decision IDs and unexpected ask boundaries. Supply a trace with no retries, resets, overrides or custom activity horizons. The tool cannot detect a missing tail; check that the arm finished before scoring. It evaluates only the horizon predictor, not the complete policy or the cost of other possible routes.

Each ask contributes its observed main request count. Before adding it to the history, compare three forecasts: five requests, the previous count for the accepted phase and the lower median of up to five prior counts for that phase. The phase comes only from the opening decision, using the default confidence threshold (0.6). Fall back to five when unavailable. The output reports counts of asks, accepted phases and asks with prior samples, then **sums of absolute errors** in requests (`fixed`, `previous`, `median`). Lower is better. Do not pool sessions or use these errors as cost savings.
