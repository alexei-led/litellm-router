# D72: offline prefix reuse experiment

Run from the repository root with the pinned Python installed. Only the standard library is needed.

```sh
uv run --offline --no-project python -B experiments/cache/demo.py
uv run --offline --no-project python -B -m unittest discover -s experiments/cache -v
```

[demo.py](demo.py) contains a synthetic 100-token prefix trace and invented prices in integer units per token. No provider rates, credentials, Redis, request logs or network access are needed. The program prints only ticks, numeric forecasts and budget results.

## Reading the replay

- Supply one exact, already-delimited prefix per settled success. `scope` stands for a resolved §3 scope, not just a session ID. Each run generates a new in-memory key. HMAC-SHA256 covers a JSON array framing scope, provider, model, deployment, effort and prefix. The history retains only digests and numeric observations, globally bounded to four most recently observed prefixes and eight completed gaps per prefix. No effort sharing or fuzzy matching.
- Tick 0 has unknown usage; tick 1 has a measured zero. Missing or invalid counters break the history chain rather than count as hits or misses. A changed token count starts a new chain. Prefix-specific usage is a fixture input, not inferred from identical text or aggregate request counters.
- For each candidate TTL, start with a cold write and replay only the gaps completed so far. Each gap strictly shorter than the TTL costs a read; otherwise it costs another write. Multiply by prefix tokens. This assumes every access restarts the TTL. Choose long for the **next** write only if strictly cheaper. At tick 21 short wins (1300 vs 1500); the second 12-tick gap closes at tick 33 and flips the choice (1900 vs 1600). The replay rejects time reversal. Forecasts never change the trace's supplied TTL or counters.
- Only explicitly listed providers have selectable TTLs. Others, and unrecognized TTLs, produce no forecast. Refresh requires a separate opt-in, a full measured read, age below the idle cutoff and exactly one tick left before expiry under the observed TTL. Among past gaps longer than the current age, count the fraction that would expire without refresh but fit after it. That fraction times the avoided write premium must strictly exceed one full read price. No remaining samples means no refresh.
- At tick 30 the 12-tick gap qualifies and the 8-tick gap is already too short. One simulated read reserves 100 units and consumes the sole count. Both limits apply across the run, once per observation at most. A reservation sends nothing, adds no hit and does not extend expiry. These are simulated read costs only, not bounds on real bills or evidence of realized savings.

## Scope

This is the owner-requested D72 experiment, not a contract or release-gate change. The [board](../../docs/team/board.md) records the scope. D66 covers production effort sharing and D69 distinguishes selection from measured outcomes. See [contract §§3, 7.2 and 10](../../docs/contract.md), [architecture: State and Security](../../docs/architecture.md) and [Phase 4 gates](../../docs/gates/README.md#phase-4-paired-evaluation-then-live). Real provider TTL behavior, usage attribution, refresh eligibility and billed savings are **NOT CHECKED**.
