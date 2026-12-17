import asyncio
import errno
import io
import json
from contextlib import redirect_stdout
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from socket import socketpair
from threading import Thread
from types import SimpleNamespace
from unittest.mock import Mock, patch

import httpx
import pytest
from adapter_probe import AdapterProbe
from diagnose import classify_body, response_error, transport_error, window_counts
from diagnose_summary import summarize_preflow
from preflow_probe import AsyncPoolRequest, PreflowProbe


def test_error_sidecar_never_retains_free_text():
    payload = b'{"error":{"type":"api_error","message":"fixture secret sentinel"}}'
    reply = httpx.Response(
        502,
        headers={
            "content-type": "application/json; charset=utf-8",
            "x-r1-emitter": "untrusted",
            "x-fixture-proxy": "upstream.example",
            "authorization": "fixture sentinel",
        },
        content=payload,
    )
    assert response_error(1, reply, 502) == {
        "slot": 1,
        "status": 502,
        "http_status": 502,
        "emitter": "unknown",
        "replica": None,
        "body_class": "api_error",
    }
    assert (
        classify_body("application/json", b'{"error":{"type":["not a category"]}}')
        == "json_other"
    )
    error = httpx.ConnectError("fixture sentinel")
    error.__cause__ = ConnectionRefusedError(errno.ECONNREFUSED, "fixture sentinel")
    assert transport_error(2, error) == {
        "slot": 2,
        "status": "ConnectError",
        "http_status": None,
        "emitter": "unknown",
        "body_class": "no_response",
        "socket_error": "ECONNREFUSED",
    }


def test_window_counts_arrivals_and_completions_independently():
    rows = [
        (0, "", 0, "", 0, 0, 1, 200, ""),
        (1, "", 0, "", 0, 0, 1, 503, ""),
        (2, "", 0, "", 0, 0, 3_000_000_000, 502, ""),
        (3, "", 0, "", 0, 2_000_000_000, 1, 200, ""),
        (4, "", 0, "", 0, 2_000_000_000, 1, 200, ""),
    ]
    result = window_counts(rows, 1, 1, len(rows))
    assert result["started_by_end"] == 3
    assert result["completed_by_end"] == 2
    assert result["http_200_by_end"] == 1
    assert result["outstanding_at_end"] == 1
    assert result["completed_after_end"] == 3


def test_adapter_probe_preserves_return_values_and_exceptions():
    async def route(payload):
        assert payload["attempt_id"] == "opaque"
        return "unchanged reply"

    async def event(path, payload):
        raise TimeoutError("fixture sentinel")

    adapter = SimpleNamespace(
        _post_route=route, queue=SimpleNamespace(_sender=event, _state=None)
    )
    observe = Mock()
    probe = AdapterProbe(adapter, observe)
    assert (
        asyncio.run(adapter._post_route({"attempt_id": "opaque"})) == "unchanged reply"
    )
    adapter.queue.observe_wait("/v1/outcome", {}, 3)
    with pytest.raises(TimeoutError, match="fixture sentinel"):
        asyncio.run(adapter.queue._sender("/v1/outcome", {}))
    assert probe.snapshot(samples=False)["queue_depth"] == 0
    adapter.queue._state = SimpleNamespace(pending=[object()], in_flight={"scope"})
    snapshot = probe.snapshot(samples=True)
    assert "preflow" not in snapshot
    assert snapshot["queue_depth"] == 1
    assert snapshot["queue_in_flight"] == 1
    assert snapshot["probe_counters"]["dequeued_outcome"] == 1
    assert [(call[0], call[4]) for call in snapshot["calls"]] == [
        ("route", "ok"),
        ("outcome", "TimeoutError"),
    ]
    assert "fixture sentinel" not in json.dumps(snapshot)
    observe.assert_called_once_with("/v1/outcome", {}, 3)


def test_ingress_distinguishes_local_502_from_relays():
    with patch.dict(
        "os.environ", {"PROXY_HOSTS": "litellm-1", "LITELLM_MASTER_KEY": "fixture-only"}
    ):
        from deploy.compose.stub_ingress import ingress

        early = Mock()
        early.request.side_effect = ConnectionRefusedError("fixture sentinel")
        relay = Mock()
        response = relay.getresponse.return_value
        response.status = 502
        response.getheader.side_effect = lambda name, default=None: (
            "application/json" if name == "content-type" else default
        )
        response.read1.side_effect = [b'{"error":{"type":"api_error"}}', b""]
        response.length = 0
        logs = io.StringIO()
        with (
            ThreadingHTTPServer(("127.0.0.1", 0), ingress.Ingress) as server,
            patch.object(
                ingress.http.client, "HTTPConnection", side_effect=[early, relay]
            ),
            patch.object(ingress, "DIAGNOSE", True),
            redirect_stdout(logs),
        ):
            thread = Thread(target=server.serve_forever)
            thread.start()
            try:
                client = httpx.Client(trust_env=False)
                with client:
                    url = f"http://127.0.0.1:{server.server_port}/v1/messages"
                    local = client.post(url, json={}, headers={"x-r1-slot": "1"})
                    upstream = client.post(url, json={}, headers={"x-r1-slot": "2"})
            finally:
                server.shutdown()
                thread.join()
    assert local.status_code == upstream.status_code == 502
    assert local.headers["x-r1-emitter"] == "ingress"
    assert upstream.headers["x-r1-emitter"] == "litellm"
    events = [
        json.loads(line.removeprefix("r1-ingress "))
        for line in logs.getvalue().splitlines()
    ]
    assert {event["stage"] for event in events if event["slot"] == 1} == {
        "proxy_connect_or_send",
        "ingress_response",
    }
    assert {event["fault"] for event in events if event["slot"] == 1} == {
        "connection_refused",
        "local_response",
    }
    assert any(
        event["stage"] == "proxy_response" and event["slot"] == 2 for event in events
    )
    assert "fixture sentinel" not in logs.getvalue()


def test_upstream_pool_reuses_idle_socket_and_discards_peer_eof(monkeypatch):
    monkeypatch.setenv("PROXY_HOSTS", "litellm-1")
    from deploy.compose.stub_ingress import ingress

    monkeypatch.setattr(ingress, "DIAGNOSE", True)
    pool = ingress.UpstreamPool("litellm-1")
    sock, peer = socketpair()
    with sock, peer:
        conn = HTTPConnection("litellm-1", 4000)
        conn.sock = sock
        pool.release(conn)
        assert pool.acquire() is conn
        pool.release(conn)
        peer.close()

        assert pool.acquire() is not conn
        assert conn.sock is None
        assert pool.snapshot() == {"reused": 1, "stale_idle": 1, "new": 1, "idle": 0}


def call(result, attempt, wall, io, pool=(), key=(), transport: int | None = 1_000):
    return {
        "endpoint": "route",
        "attempt": attempt,
        "wall_ns": wall,
        "elapsed_ns": 420_000_000 if result == "TimeoutError" else 5_000_000,
        "result": result,
        "transport_ns": transport,
        "key_reads_ns": list(key),
        "pool": list(pool),
        "io": io,
    }


def test_preflow_summary_separates_unreached_cancelled_and_unjoined_stages():
    snapshot = {
        "versions": {},
        "limits": {},
        "loop": "Loop",
        "cpu_s": 1.0,
        "call_drops": 0,
        "lag_drops": 0,
        "lag": [(150, 7_000_000, 0), (50, 1_000_000, 0)],
        "calls": [
            call(
                "ok",
                "a",
                100,
                [
                    ["write_headers", 1, 4, "complete"],
                    ["write_body", 4, 10, "complete"],
                    ["receive_headers", 10, 4_000_010, "complete"],
                ],
            ),
            # Cancelled while sending: the open span is censored, not a stage.
            call(
                "TimeoutError",
                "b",
                100,
                [["connect", 5, 9, "complete"], ["write_headers", 9, None, None]],
                pool=[{"queued_ns": 2, "assigned_ns": 6, "wait_exit_ns": 8}],
            ),
            # Never reached the transport and has no Go arrival stamp.
            call("TimeoutError", "c", 100, [], transport=None),
            call("ok", "before-window", 1, []),
        ],
    }
    summary = summarize_preflow(snapshot, 100, {"b": {"route_arrival": 130_000_100}})
    counts = summary["counts"]
    assert counts["route/ok/calls"] == 1
    assert counts["route/ok/reused"] == 1
    assert counts["route/timeout/calls"] == 2
    assert counts["route/timeout/connect_new"] == 1
    assert counts["route/timeout/write_headers_incomplete"] == 1
    assert counts["route/timeout/connection_unknown"] == 1
    assert counts["route/timeout/no_flow_stamp"] == 1
    timeout = summary["stage_ms"]["route/timeout"]
    assert timeout["start_to_flow"]["n"] == 1
    assert "write_headers" not in timeout
    assert timeout["pool_enqueue_to_assign"]["n"] == 1
    assert timeout["start_to_transport"]["n"] == 1
    assert summary["stage_ms"]["route/ok"]["receive_headers"]["n"] == 1
    assert summary["loop_lag_ms"]["n"] == 1


class Reply(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_POST(self):
        self.rfile.read(int(self.headers["content-length"]))
        self.send_response(200)
        self.send_header("content-length", "2")
        self.end_headers()
        self.wfile.write(b"ok")

    def log_message(self, format, *args):
        pass


@pytest.mark.parametrize(
    "fail_early", [False, True], ids=["pool-order", "early-failure"]
)
def test_preflow_probe_sees_new_then_reused_connection_and_pool_order(fail_early):
    server = ThreadingHTTPServer(("127.0.0.1", 0), Reply)
    Thread(target=server.serve_forever, daemon=True).start()
    url = f"http://127.0.0.1:{server.server_port}/"

    async def scenario():
        client = httpx.AsyncClient(
            trust_env=False,
            limits=httpx.Limits(max_connections=1, max_keepalive_connections=1),
        )
        adapter = SimpleNamespace(
            _client=lambda: client,
            _read_key=Mock(),
            queue=SimpleNamespace(_sender=Mock(), _state=None),
        )

        async def operation(payload):
            if fail_early and payload["attempt_id"] == "two":
                raise RuntimeError("request failed before entering the pool")
            adapter._read_key()
            return (await adapter._client().post(url, content=b"{}")).status_code

        adapter._post_route = operation
        preflow = PreflowProbe(adapter)
        probe = AdapterProbe(adapter, Mock(), preflow)
        async with client:
            with preflow.active():
                first = await adapter._post_route({"attempt_id": "one"})
                stalled = asyncio.Event()
                wait = AsyncPoolRequest.wait_for_connection

                async def signal(request, timeout=None):
                    if request.connection is None:
                        stalled.set()
                    return await wait(request, timeout=timeout)

                # Keep the pool slot until the second call actually waits for it.
                async with client.stream("POST", url, content=b"{}") as response:
                    with patch.object(AsyncPoolRequest, "wait_for_connection", signal):
                        async with asyncio.TaskGroup() as tasks:
                            second = tasks.create_task(
                                adapter._post_route({"attempt_id": "two"})
                            )
                            await asyncio.wait_for(stalled.wait(), timeout=5)
                            await response.aread()
                        second_status = second.result()
                third = await adapter._post_route({"attempt_id": "three"})
        return (first, second_status, third), probe.snapshot(samples=True)["preflow"]

    try:
        if fail_early:
            with pytest.RaisesGroup(
                pytest.RaisesExc(
                    RuntimeError, match="request failed before entering the pool"
                )
            ):
                asyncio.run(scenario())
            return
        statuses, snapshot = asyncio.run(scenario())
    finally:
        server.shutdown()
        server.server_close()
    assert statuses == (200, 200, 200)
    by_attempt = {c["attempt"]: c for c in snapshot["calls"]}
    first_io = {name for name, *_ in by_attempt["one"]["io"]}
    assert "connect" in first_io
    for attempt in ("two", "three"):
        assert "connect" not in {name for name, *_ in by_attempt[attempt]["io"]}
    assert all(len(c["key_reads_ns"]) == 1 for c in snapshot["calls"])
    waited = [
        attempt
        for c in snapshot["calls"]
        for attempt in c["pool"]
        if "waiting" in attempt
    ]
    assert waited, "one of the concurrent calls must queue on the one-slot pool"
    for attempt in waited:
        assert attempt["queued_ns"] <= attempt["assigned_ns"] <= attempt["wait_exit_ns"]
        assert attempt["waiting"]["limit"] == 1
    assert snapshot["limits"]["max_connections"] == 1


@pytest.mark.parametrize(
    "trial, keepalive", [("split", 20), ("keepalive", 100), ("route-no-idle", 0)]
)
def test_preflow_trial_uses_the_selected_pools(trial, keepalive):
    async def scenario():
        async with httpx.AsyncClient(trust_env=False, timeout=1.0) as original:
            adapter = SimpleNamespace(_client=lambda: original, _read_key=Mock())
            probe = PreflowProbe(adapter, trial=trial)

            def select(endpoint):
                scope = probe.begin(endpoint, None, 0, 0)
                try:
                    return adapter._client()
                finally:
                    probe.end(scope, "ok")

            try:
                route = select("route")
                event = select("outcome")
                assert select("attempt") is event
                assert select("route") is route
                if trial == "split":
                    assert route is original and event is not original
                    limits = probe.event_limits
                elif trial == "route-no-idle":
                    assert event is original and route is not original
                    assert probe.event_limits["max_keepalive_connections"] == 20
                    limits = probe.limits
                else:
                    assert route is event and route is not original
                    limits = probe.limits
                assert limits == {
                    "max_connections": 100,
                    "max_keepalive_connections": keepalive,
                    "keepalive_expiry_s": 5.0,
                }
            finally:
                await probe.close_trial()
            assert (route if trial == "route-no-idle" else event).is_closed
            assert not original.is_closed

    asyncio.run(scenario())
