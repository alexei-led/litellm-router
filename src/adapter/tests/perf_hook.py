"""Opt-in loopback hot-path measurement (run explicitly with pytest -s)."""

import asyncio
import base64
import cProfile
import hmac
import json
import math
import pstats
import tracemalloc
from copy import deepcopy
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from threading import Lock, Thread
from time import perf_counter_ns, sleep

import adapter_test_support as fixtures
import pytest
from adapter_test_support import (
    Wire,
    load,
    snapshot_hook_body,
)
from test_fixtures_load import example

# Pytest discovers these fixture factories in this module by name.
modules = fixtures.modules
proxy_case = fixtures.proxy_case


@pytest.fixture
def wire():
    class MeasuredWire(Wire):
        connections = 0
        event_delay = 0.0

    state = MeasuredWire()
    wire_lock = Lock()

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"
        wbufsize = 8192  # Send the headers and small fixture reply together.
        disable_nagle_algorithm = True

        def do_POST(self):
            raw_request = self.rfile.read(int(self.headers["Content-Length"]))
            is_event = self.path in {"/v1/outcome", "/v1/attempt"}
            if is_event and state.event_delay:
                sleep(state.event_delay)
            with wire_lock:
                status, body = state.handle(self.path, self.headers, raw_request)
            raw = b"" if body is None else json.dumps(body).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def log_message(self, format, *args):
            pass

    class Server(ThreadingHTTPServer):
        request_queue_size = 64

        def process_request(self, request, client_address):
            state.connections += 1
            super().process_request(request, client_address)

    with Server(("127.0.0.1", 0), Handler) as server:
        thread = Thread(target=server.serve_forever, kwargs={"poll_interval": 0.02})
        thread.start()
        try:
            yield state, f"http://127.0.0.1:{server.server_port}"
        finally:
            server.shutdown()
            thread.join()


def summary(samples):
    samples = sorted(samples)
    return {
        name: round(samples[math.ceil(len(samples) * p) - 1] / 1e6, 3)
        for name, p in (
            ("p50_ms", 0.50),
            ("p95_ms", 0.95),
            ("p99_ms", 0.99),
            ("max_ms", 1),
        )
    }


def test_hook_hot_path(proxy_case, modules, monkeypatch):
    cb, sidecar, setup = proxy_case
    adapter, _ = modules
    case = load("route/new-ask.json")
    sidecar.reply = example(case["expect"]["reply"])
    incoming = case["input"]
    template = deepcopy(incoming["body"])
    template["litellm_metadata"] = {"headers": incoming["headers"]}
    snapshot_hook_body(template)
    samples = {}

    def capture(obj, name):
        original = getattr(obj, name)

        def timed(*args, **kwargs):
            start = perf_counter_ns()
            try:
                return original(*args, **kwargs)
            finally:
                samples.setdefault(name, []).append(perf_counter_ns() - start)

        monkeypatch.setattr(obj, name, timed)

    for obj, name in (
        (adapter, "project_request"),
        (cb, "_signed_headers"),
        (cb, "_apply"),
        (cb.queue, "put"),
    ):
        capture(obj, name)

    async def run():
        token = await setup(case)

        async def hook():
            start = perf_counter_ns()
            out = await cb.async_pre_call_hook(
                token, None, template, "anthropic_messages"
            )
            end = perf_counter_ns()
            assert out["model"] == sidecar.reply["model"]
            return end - start

        async def routes(concurrency, per_worker):
            async def worker():
                return [await hook() for _ in range(per_worker)]

            start = perf_counter_ns()
            values = [
                v
                for batch in await asyncio.gather(
                    *(worker() for _ in range(concurrency))
                )
                for v in batch
            ]
            return {
                **summary(values),
                "requests_per_sec": round(
                    len(values) * 1e9 / (perf_counter_ns() - start)
                ),
            }

        try:
            await hook()
            pool = (
                cb._client()._transport._pool
            )  # Observe the pinned client's effective defaults.
            print("pool", pool._max_connections, pool._max_keepalive_connections)
            for concurrency in (1, 8, 16):
                print(
                    "hook",
                    concurrency,
                    await routes(concurrency, 320 // concurrency),
                    "total_connections",
                    sidecar.connections,
                    "retained_connections",
                    len(pool.connections),
                )
            for connection in ("keep-alive", "close"):
                cb._client().headers["Connection"] = connection
                await hook()  # Start both timed arms with a warmed client.
                accepted = sidecar.connections
                print(
                    "hook",
                    connection,
                    await routes(1, 100),
                    "new_connections",
                    sidecar.connections - accepted,
                )
                await cb.aclose()

            await hook()  # Reuse an established connection to drain events.
            # A fixed receipt keeps this separate from route latency and avoids queue overflow.
            payload = {"receipt": sidecar.last_receipt, "kind": "failure"}
            waits = []
            cb.queue.observe_wait = lambda _path, _payload, ns: waits.append(ns)
            start = perf_counter_ns()
            for _ in range(200):
                cb._enqueue_outcome(payload)
            await cb.drain()
            assert len(sidecar.events) == 200
            print(
                "queue",
                summary(waits),
                "events_per_sec",
                round(200e9 / (perf_counter_ns() - start)),
            )
            print(
                "sync_sections",
                {name: summary(values) for name, values in samples.items()},
            )

            tracemalloc.start()
            try:
                before = tracemalloc.get_traced_memory()[0]
                await hook()
                current, peak = tracemalloc.get_traced_memory()
            finally:
                tracemalloc.stop()
            print(
                "one_hook_traced_bytes",
                {"retained_delta": current - before, "peak_delta": peak - before},
            )

            lag = []
            period_ns = 1_000_000

            async def heartbeat():
                while True:
                    start = perf_counter_ns()
                    await asyncio.sleep(period_ns / 1e9)
                    lag.append(max(0, perf_counter_ns() - start - period_ns))

            probe = asyncio.create_task(heartbeat())
            try:
                await routes(1, 100)
            finally:
                probe.cancel()
                await asyncio.gather(probe, return_exceptions=True)
            print(
                "event_loop_lag",
                summary(lag),
                "over_1ms",
                sum(ns > period_ns for ns in lag),
                "samples",
                len(lag),
            )

            with cProfile.Profile() as profile:
                await routes(1, 100)
            stats = pstats.Stats(profile).strip_dirs().sort_stats("cumulative")
            stats.print_stats("router_adapter.py", 30)
            stats.print_stats(r"\((dumps|loads|raw_decode)\)")
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize("senders", (1, 2, 4, 8))
def test_event_drain(senders, proxy_case, modules):
    cb, sidecar, _ = proxy_case
    adapter, _ = modules
    sidecar.event_delay = 0.016  # Expose serial send time without running the stack.
    events = []
    for i in range(200):
        raw = base64.urlsafe_b64decode(
            fixtures.receipt(
                {
                    "identity": {"tenant": "test"},
                    "attempt_id": f"018bcfe5-6800-7000-8000-{i:012x}",
                }
            )
            + "==="
        )[:-16]
        raw = raw[:1] + (i % 50 + 1).to_bytes(32, "big") + raw[33:]
        token = (
            base64.urlsafe_b64encode(
                raw + hmac.digest(fixtures.KEY, raw, "sha256")[:16]
            )
            .rstrip(b"=")
            .decode()
        )
        events.append(("/v1/outcome", {"receipt": token, "kind": "failure"}))
    # The drain benchmark supplies receipts without a route call.
    sidecar.issued_receipts.update(payload["receipt"] for _, payload in events)

    async def run():
        # The omitted argument exercises the original queue for the before run.
        opts = {} if senders == 1 else {"senders": senders}
        cb.queue = adapter.EventQueue(
            cb._send_event, size=256, timeout_seconds=1, counters=cb.counters, **opts
        )
        waits = []
        cb.queue.observe_wait = lambda _path, _payload, ns: waits.append(ns)
        try:
            start = perf_counter_ns()
            for path, payload in events:
                cb.queue.put(path, payload)
            await cb.drain()
            elapsed = perf_counter_ns() - start
            assert len(sidecar.events) == len(events)
            assert cb.counters.snapshot() == {}
            pool = cb._client()._transport._pool
            print(
                "event_drain",
                senders,
                summary(waits),
                "events_per_sec",
                round(len(events) * 1e9 / elapsed, 1),
                "connections",
                sidecar.connections,
                "retained",
                len(pool.connections),
                "limits",
                (pool._max_connections, pool._max_keepalive_connections),
            )
        finally:
            await cb.aclose()

    asyncio.run(run())
