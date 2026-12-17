"""Measurement wrappers installed only by the local diagnosis harness."""

import asyncio
import time
from collections import Counter, deque


class AdapterProbe:
    def __init__(self, adapter, observe, preflow=None):
        self.adapter = adapter
        self.preflow = preflow
        self.counters = Counter()
        self.calls = deque(maxlen=32768)
        route = adapter._post_route
        send = adapter.queue._sender

        async def post_route(payload):
            return await self.measure("route", payload["attempt_id"], route, payload)

        async def send_event(path, payload):
            await self.measure(path.removeprefix("/v1/"), None, send, path, payload)

        def dequeue(path, payload, ns):
            self.counters[f"dequeued_{path.removeprefix('/v1/')}"] += 1
            observe(path, payload, ns)

        adapter._post_route = post_route
        adapter.queue._sender = send_event
        adapter.queue.observe_wait = dequeue

    async def measure(self, endpoint, attempt, operation, *args):
        now = time.time_ns()
        start = time.monotonic_ns()
        self.counters[f"started_{endpoint}"] += 1
        result = "ok"
        scope = (
            self.preflow.begin(endpoint, attempt, now, start) if self.preflow else None
        )
        try:
            return await operation(*args)
        except asyncio.CancelledError:
            result = "cancelled"
            raise
        except Exception as error:
            result = type(error).__name__
            raise
        finally:
            if scope is not None and self.preflow is not None:
                self.preflow.end(scope, result)
            self.counters[f"finished_{endpoint}"] += 1
            self.counters[f"result_{endpoint}_{result}"] += 1
            if len(self.calls) == self.calls.maxlen:
                self.counters["call_trace_dropped"] += 1
            self.calls.append(
                (endpoint, attempt, now, time.monotonic_ns() - start, result)
            )

    def snapshot(self, samples):
        state = self.adapter.queue._state
        snapshot = {
            "now_unix_ns": time.time_ns(),
            "queue_depth": len(state.pending) if state is not None else 0,
            "queue_in_flight": len(state.in_flight) if state is not None else 0,
            "probe_counters": dict(self.counters),
            "calls": list(self.calls) if samples else [],
        }
        if self.preflow is not None:
            snapshot["preflow"] = self.preflow.snapshot(samples)
        return snapshot
