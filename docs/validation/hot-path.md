# Component hot-path measurements

Measured 2026-12-12 for the component comparison, not the R1 gate. The policy microbenchmark used 21% fewer allocations. The three HTTP route cases used 2–5% fewer allocations per request. HTTP latency did not improve in every case. The adapter now sends events concurrently across scopes and keeps enqueue order within each scope.

These results do not explain the [R1 failure at 200 requests/s](r1.md) or change the gate.

## Method

- 2026-12-12, Apple M5 Pro, macOS 27.2.1 arm64. Go 1.27.4 (`GOMAXPROCS=15`), CPython 3.13.16, LiteLLM 1.109.0, HTTPX 0.29.0.
- Go: before is `faa0c0b`; after adds catalog/policy lookup reuse. Both arms use the same benchmark source. A Go build overlay selects the three original production files for the before arm. Run three alternating pairs of 1,000 operations per case. Tables show the median of the three results for each metric, not pooled latency samples.
- HTTP: real `server` and `flow` in a loopback `httptest` server, memory store, distinct pre-signed requests, stub classifier without injected delay. Each worker sends the next request after reading the prior reply. Setup seeds route state and issues receipts for event cases outside the timer. The outcome is a failure event; the attempt reports a route hop. Each run checks HTTP status, and the first reply of each route shape checks the fixture reason. Latency includes the loopback client and reply read; records are measured separately, not written to disk in this test.
- Python: real adapter hook, pinned LiteLLM Router and guard, mocked auth/cache dependencies from the adapter fixture, and a loopback HTTP/1.1 sidecar stub. Closed-loop route arms use 320 calls each. Compare keep-alive to `Connection: close` over separate 100-call single-worker arms. Drain 200 events in a separate arm without concurrent routes. Use `tracemalloc`, `cProfile`, and the event-loop heartbeat on separate passes, not during the reported route arms.
- Evidence: [Go before](https://github.com/alexei-led/litellm-model-router/blob/3728ebe0163026bbe0b7f4e16b086e5c69c8c233/perf/hot-path/evidence/go-before.txt), [Go after](https://github.com/alexei-led/litellm-model-router/blob/3728ebe0163026bbe0b7f4e16b086e5c69c8c233/perf/hot-path/evidence/go-after.txt), [pprof before](https://github.com/alexei-led/litellm-model-router/blob/3728ebe0163026bbe0b7f4e16b086e5c69c8c233/perf/hot-path/evidence/before-pprof.txt), [pprof after](https://github.com/alexei-led/litellm-model-router/blob/3728ebe0163026bbe0b7f4e16b086e5c69c8c233/perf/hot-path/evidence/after-pprof.txt), [Python](https://github.com/alexei-led/litellm-model-router/blob/3728ebe0163026bbe0b7f4e16b086e5c69c8c233/perf/hot-path/evidence/python.txt). The pprof text exports use the five HTTP cases at concurrency 8. They include process setup and loopback client goroutines. The initial profile at 2,000 operations and concurrency 32 returned one HTTP 503 in the continuation case. Its cause is NOT CHECKED; neither arm from that profile pair is used.

## Go before → after

| HTTP case         |    Requests/s |        p50 ms |        p95 ms |        p99 ms | Allocations/op |
| ----------------- | ------------: | ------------: | ------------: | ------------: | -------------: |
| Continuation, c1  |   6118 → 6848 | 0.148 → 0.136 | 0.276 → 0.247 | 0.437 → 0.402 |    1563 → 1493 |
| Continuation, c8  | 20202 → 20739 | 0.373 → 0.368 | 0.710 → 0.688 | 0.998 → 0.878 |    1575 → 1503 |
| Continuation, c32 | 19540 → 24282 | 1.232 → 0.890 | 4.305 → 3.725 | 6.211 → 5.387 |    1571 → 1499 |
| Review, c1        |   7109 → 6897 | 0.128 → 0.128 | 0.258 → 0.271 | 0.408 → 0.472 |    1724 → 1682 |
| Review, c8        | 18464 → 19124 | 0.411 → 0.399 | 0.757 → 0.733 | 0.984 → 0.935 |    1736 → 1692 |
| Review, c32       | 22688 → 23319 | 1.250 → 1.185 | 3.356 → 3.310 | 4.803 → 4.530 |    1731 → 1690 |
| New ask, c1       |   7512 → 7755 | 0.120 → 0.117 | 0.239 → 0.229 | 0.396 → 0.380 |    1406 → 1370 |
| New ask, c8       | 20618 → 20604 | 0.362 → 0.366 | 0.667 → 0.690 | 0.952 → 0.912 |    1416 → 1380 |
| New ask, c32      | 27326 → 26736 | 1.008 → 1.030 | 2.825 → 2.910 | 4.201 → 4.224 |    1409 → 1375 |
| Outcome, c1       | 18220 → 17872 | 0.051 → 0.051 | 0.067 → 0.074 | 0.172 → 0.159 |      252 → 252 |
| Outcome, c8       | 48265 → 49376 | 0.134 → 0.134 | 0.332 → 0.343 | 0.557 → 0.490 |      252 → 252 |
| Outcome, c32      | 76194 → 73481 | 0.281 → 0.279 | 1.085 → 1.013 | 1.803 → 2.428 |      253 → 253 |
| Attempt, c1       | 18460 → 17303 | 0.050 → 0.050 | 0.080 → 0.082 | 0.167 → 0.177 |      251 → 251 |
| Attempt, c8       | 50708 → 50393 | 0.131 → 0.133 | 0.329 → 0.328 | 0.567 → 0.459 |      251 → 251 |
| Attempt, c32      | 69228 → 66876 | 0.307 → 0.310 | 1.168 → 1.271 | 2.865 → 2.282 |      252 → 252 |

| Parallel component                      |       ns/op |      Bytes/op | Allocations/op |
| --------------------------------------- | ----------: | ------------: | -------------: |
| Strict route decode                     | 7710 → 7265 | 12292 → 12316 |      234 → 234 |
| Typed route validation                  | 7080 → 4742 | 11322 → 11230 |      221 → 220 |
| Table policy, new ask                   | 6341 → 3866 |  11662 → 8151 |      168 → 133 |
| Receipt sign and verify                 |   490 → 415 |   1905 → 1910 |        24 → 24 |
| Memory read, shared scope               |   335 → 276 |     204 → 208 |          7 → 7 |
| Memory read and commit, separate scopes | 1569 → 1397 |   4337 → 4330 |        27 → 27 |
| JSONL encode and write to `io.Discard`  |   265 → 236 |     788 → 783 |          6 → 6 |

The component times are inverse throughput at the reported worker count, not per-request latency. Unchanged paths also moved between runs. Do not attribute those timing differences to the patch.

The first route-only profile showed deep model copies in the hot path. In the later HTTP baseline profile, `Catalog.Model` accounted for 14% of sampled allocated bytes and `checkJSON` for 44% (cumulative). Table selection now reads only the two IDs it needs. Table and Auto gates reuse one detached model copy, and Auto candidate enumeration reuses it across the alias's supported efforts. Catalog access still does not expose mutable shared data. Strict validation remains unchanged. The CPU profile is mostly runtime/system time. The block profile is mostly channel and `select` waits, including the client and test harness; mutex profiles do not justify changing lock granularity from this sample.

## Python baseline and transport comparison

These hook measurements precede the event queue change. The final two rows isolate connection reuse in the same adapter with the same fixture.

| Hook arm                                 | Requests/s | p50 ms | p95 ms | p99 ms | Connections                     |
| ---------------------------------------- | ---------: | -----: | -----: | -----: | ------------------------------- |
| Default, c1                              |       1468 |  0.657 |  0.824 |  0.939 | 1 accepted so far, 1 retained   |
| Default, c8                              |       1574 |  4.813 |  5.875 | 10.107 | 8 accepted so far, 8 retained   |
| Default, c16                             |        953 |  6.892 | 56.252 | 93.535 | 11 accepted so far, 11 retained |
| c1, warm keep-alive                      |       1099 |  0.884 |  1.065 |  1.159 | 0 new                           |
| c1, warm client with `Connection: close` |        980 |  0.982 |  1.191 |  1.433 | 100 new                         |

- The effective HTTPX pool limits were 100 active and 20 idle connections. The c16 slowdown appeared below both limits; more pool capacity is not supported by this run. The c32 experiment hit fixture connection resets and did not produce a valid result. The cause of the c16 tail is NOT CHECKED.
- With no artificial response delay, the original single consumer sent all 200 events at 2,124 events/s without drops. Queue residence was 48.4/88.9/92.7 ms p50/p95/p99 when all 200 were enqueued at once.
- Over 100 profiled c1 calls, `_post_route` had 80 ms cumulative execution time and `_guard` had 30 ms. `json.dumps` and `json.loads` had 1 ms and 2 ms total respectively across the profiled main thread, including calls by the guard and HTTP client. Coroutine profile times exclude suspension. Timed synchronous sections stayed below 1 ms: max signing (with key read) 0.213 ms, apply 0.017 ms, projection 0.004 ms, enqueue 0.011 ms. The 1 ms heartbeat had 50 samples and no extra delay over 1 ms. These results do not bound synchronous work for large inputs or production guardrails.
- One warm route call had a 14,837-byte retained delta and a 287,549-byte peak delta in `tracemalloc`. This is a traced process-memory sample, not an allocation count; it includes the loopback fixture.

## Python event drain before → after

The [R1 diagnostic run](https://github.com/alexei-led/litellm-model-router/pull/80) measured about 83 events/s arriving and 61.5 events/s completing across two replicas, each with one sender, during a 200 requests/s run. Per-replica queue residence p95 was 4.15–4.28 s. To compare sender counts, enqueue 200 signed outcomes for 50 scopes against a loopback HTTP/1.1 endpoint that waits 16 ms before each response. This is a controlled delay, not a reproduction of the diagnostic run. Do not run routes during this test. The original one-sender queue is the before arm; the new scheduler is the after arm. All 200 events arrived in every arm, with no queue drops or send failures.

| Queue              | Events/s | Queue p50 ms | Queue p95 ms | Queue p99 ms | Accepted / retained connections |
| ------------------ | -------: | -----------: | -----------: | -----------: | ------------------------------: |
| Original, 1 sender |     43.9 |         2264 |         4296 |         4484 |                           1 / 1 |
| New, 1 sender      |     44.6 |         2226 |         4270 |         4428 |                           1 / 1 |
| New, 2 senders     |     89.3 |         1089 |         2109 |         2192 |                           2 / 2 |
| New, 4 senders     |    176.2 |          542 |         1057 |         1097 |                           4 / 4 |
| New, 8 senders     |    328.3 |          299 |          559 |          577 |                           8 / 8 |

Four senders did not reach 200 events/s. Eight sent 328/s with the same default HTTPX limits of 100 active and 20 idle connections. The event senders still share the existing client with route calls. The stub reused all eight connections; no new pool or keep-alive setting is needed for this case. The injected delay is only part of observed send time, and the result is not a full-stack capacity claim. See [event before](https://github.com/alexei-led/litellm-model-router/blob/fbf74a095acf35d5098a89a9f61ca5d831891d3f/perf/hot-path/evidence/event-before.txt) and [event after](https://github.com/alexei-led/litellm-model-router/blob/fbf74a095acf35d5098a89a9f61ca5d831891d3f/perf/hot-path/evidence/event-after.txt).

The queue keeps a single global backlog of 256 waiting events. Overflow still drops the oldest waiting event; the send timeout is still 1 s ([contract §4](../contract.md#4-adapter-hooks-litellm-v11090-and-later)). A sender takes the oldest event whose scope has no in-flight send. Both event endpoints use the version and scope hash in the receipt as the scheduler key ([§5.2](../contract.md#52-post-v1outcome-and-post-v1attempt), [§7.5](../contract.md#75-receipt)). The sidecar still verifies the receipt. Stateless receipts have no scope state and group by receipt instead. One adapter preserves local enqueue order within a scope, including across attempts; it does not serialize separate scopes or replicas. A timed-out send releases the slot, not a promise that a remote write stopped.

## Reproduce

From the repo root:

```sh
GOTOOLCHAIN=go1.27.4 go -C src/service test ./internal/flow -run '^$' \
  -bench 'Benchmark(HTTPHotPath|HotPathComponents)$' -benchmem -benchtime=1000x
uv run --offline --no-project --python 3.13 \
  --with-requirements src/adapter/tests/requirements.txt \
  --with-requirements src/adapter/tests/requirements-litellm.txt \
  python -B -m pytest -q -s src/adapter/tests/perf_hook.py
```

For the before arm, add `-overlay` with replacements for `internal/catalog/catalog.go`, `internal/policy/auto_select.go`, and `internal/policy/table.go`, each from `faa0c0b`. Use absolute paths in the overlay. For the HTTP profiles, use `-bench '^BenchmarkHTTPHotPath$/./^c8$'` with `-cpuprofile`, `-memprofile`, `-mutexprofile`, `-blockprofile`, and `-o` paths outside the checkout. The Go defaults do not run benchmarks in normal tests. The Python file is opt-in. There is no wall-clock CI threshold.

## Not checked

**NOT CHECKED:** local Redis performance (`redis-server` was not on `PATH`; the Go module has no Redis test double); concurrent route and event load through the adapter; real classifier, provider, or auth/database latency; full-stack R1, deploy-host capacity, and whether these changes affect the 200 rps failure. No contract limit, pool setting, or timeout changed.
