"""Run E11 against the stock proxy and synthetic loopback endpoints."""

import asyncio
import json
import math
import os
import platform
import socket
import sys
from collections import Counter
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import version
from pathlib import Path
from threading import Thread
from time import monotonic_ns, sleep
from typing import ClassVar

MODELS = {"route-b": "claude-opus-4-6", "route-c": "claude-sonnet-4-6"}
ERROR_TYPES = {429: "rate_limit_error", 500: "api_error", 529: "overloaded_error"}
OUTCOME_WORKERS = 4
LOADED_LOOPS = 20
TOOL = {"type": "tool_use", "id": "toolu_e11", "name": "probe", "input": {}}


def loopback_only(event, args):
    if (
        event == "socket.connect"
        and isinstance(args[1], tuple)
        and args[1][0] not in ("127.0.0.1", "::1")
    ):
        raise RuntimeError("E11 blocks non-loopback connections")
    if event == "socket.getaddrinfo" and args[0] not in ("127.0.0.1", "::1", None):
        raise RuntimeError("E11 blocks external DNS lookups")


def message(model, tools=False):
    return {
        "id": "msg_e11",
        "type": "message",
        "role": "assistant",
        "model": model,
        "content": [TOOL if tools else {"type": "text", "text": f"served {model}"}],
        "stop_reason": "tool_use" if tools else "end_turn",
        "stop_sequence": None,
        "usage": {"input_tokens": 20, "output_tokens": 4},
    }


def frames(reply):
    (block,) = reply["content"]
    tool = block["type"] == "tool_use"
    yield {
        "type": "message_start",
        "message": {**reply, "content": [], "stop_reason": None},
    }
    yield {
        "type": "content_block_start",
        "index": 0,
        "content_block": block if tool else {"type": "text", "text": ""},
    }
    yield {
        "type": "content_block_delta",
        "index": 0,
        "delta": {"type": "input_json_delta", "partial_json": "{}"}
        if tool
        else {"type": "text_delta", "text": block["text"]},
    }
    yield {"type": "content_block_stop", "index": 0}
    yield {
        "type": "message_delta",
        "delta": {"stop_reason": reply["stop_reason"], "stop_sequence": None},
        "usage": {"output_tokens": 4},
    }
    yield {"type": "message_stop"}


def sse(event):
    return f"event: {event['type']}\ndata: {json.dumps(event)}\n\n".encode()


class Stub(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    hits: ClassVar[list[dict]] = []
    route: ClassVar[dict[tuple[str, int], int]] = {}
    outcome: ClassVar[dict[tuple[str, int], tuple[int, int]]] = {}

    def setup(self):
        super().setup()
        self.connection.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)

    def log_message(self, format, *args):
        pass

    def reply(self, status, body=b"", content_type="application/json"):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        arrival = monotonic_ns()
        if self.path in ("/v1/route", "/v1/outcome"):
            key = body["label"], body["count"]
            if self.path == "/v1/route":
                assert key not in self.route, key
                self.route[key] = arrival
            else:
                assert key not in self.outcome, key
                self.outcome[key] = (body["t1"], arrival)
            self.reply(204)
            return
        if self.path != "/v1/messages":
            self.reply(404)
            return
        model = body["model"]
        label = body["messages"][0]["content"]
        primary = model == MODELS["route-b"]
        plan = label.split("_", 1)[1] if not label.startswith("lag-") else "B200"
        midstream = primary and plan == "Bmid-C200"
        arm = plan.split("-")[0 if primary else 1]
        status = 200 if midstream else int(arm[1:])
        if not label.startswith("lag-"):
            self.hits.append(
                {
                    "hook": "upstream",
                    "label": label,
                    "body": body,
                    "status": status,
                    "path": self.path,
                    "headers": {
                        name: self.headers.get(name)
                        for name in (
                            "content-length",
                            "content-type",
                            "anthropic-version",
                            "anthropic-beta",
                        )
                    },
                }
            )
        if status != 200:
            error_type = ERROR_TYPES[status]
            if plan == "B500-C500" and primary:
                error_type = "overloaded_error"
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("x-e11-mock", "upstream")
            payload = json.dumps(
                {
                    "type": "error",
                    "error": {
                        "type": error_type,
                        "message": "synthetic upstream error",
                    },
                }
            ).encode()
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)
            return
        reply = message(
            model, tools=label.startswith("lag-") and len(body["messages"]) == 1
        )
        if not body.get("stream"):
            self.reply(200, json.dumps(reply).encode())
            return
        chunks = list(frames(reply))
        if midstream:
            prefix = b"".join(map(sse, chunks[:3]))
            error = sse(
                {
                    "type": "error",
                    "error": {
                        "type": "overloaded_error",
                        "message": "synthetic stream error",
                    },
                }
            )
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(prefix) + len(error)))
            self.end_headers()
            self.wfile.write(prefix)
            self.wfile.flush()
            sleep(0.05)
            self.wfile.write(error)
        else:
            self.reply(200, b"".join(map(sse, chunks)), "text/event-stream")


def request(label, stream=True, history=None):
    return {
        "model": "router/auto",
        "stream": stream,
        "max_tokens": 32,
        "messages": history or [{"role": "user", "content": label}],
        "tools": [{"name": "probe", "input_schema": {"type": "object"}}]
        if label.startswith("lag-")
        else [],
    }


async def sse_events(response):
    event = None
    async for line in response.aiter_lines():
        if line.startswith("data: "):
            event = json.loads(line[6:])
        elif not line and event is not None:
            yield event
            event = None


async def matrix(client, probe, work):
    from probe import ALIAS, FALLBACK, OUTPUT_CONFIG, PRIMARY, THINKING

    journal = []
    for stream in (False, True):
        plans = ["B529-C200", "B529-C500", "B529", "B500", "B429", "B500-C500"]
        if stream:
            plans.append("Bmid-C200")
        for plan in plans:
            label = f"s{int(stream)}_{plan}"
            start = len(probe.events)
            start_hits = len(Stub.hits)
            response = await client.post("/v1/messages", json=request(label, stream))
            events = (
                [event async for event in sse_events(response)]
                if "text/event-stream" in response.headers["content-type"]
                else []
            )
            async with asyncio.timeout(5):
                if plan in {"B529-C200", "Bmid-C200"}:
                    while not any(
                        event["hook"] == "log_success" for event in probe.events[start:]
                    ):
                        await asyncio.sleep(0.001)
            hooks = probe.events[start:]
            assert all(event["stamp"] == [label, 1] for event in hooks), hooks
            assert [event["model"] for event in hooks if event["hook"] == "pre"] == [
                ALIAS
            ], hooks
            hits = Stub.hits[start_hits:]
            journal.append(
                {
                    "case": label,
                    "hits": hits,
                    "hooks": hooks,
                    "client_status": response.status_code,
                    "client_body": events if events else response.json(),
                }
            )
            (work / "signals.jsonl").write_text(
                "".join(json.dumps(row) + "\n" for row in journal)
            )
            if plan == "Bmid-C200":
                continue  # Observe, not prescribe, the after-content path.
            success = plan == "B529-C200"
            fallback = "-C" in plan
            statuses = [int(arm[1:]) for arm in plan.split("-")]
            assert [hit["status"] for hit in hits] == statuses
            assert [hit["body"]["model"] for hit in hits] == [MODELS[PRIMARY]] + (
                [MODELS[FALLBACK]] if fallback else []
            )
            assert all(
                hit["path"] == "/v1/messages"
                and hit["body"].get("stream", False) == stream
                for hit in hits
            )
            assert all(
                hit["body"].get("thinking") == THINKING
                and hit["body"].get("output_config") == OUTPUT_CONFIG
                for hit in hits
            )
            if fallback:
                first, second = (
                    {k: v for k, v in hit["body"].items() if k != "model"}
                    for hit in hits
                )
                assert first == second
            counts = Counter(event["hook"] for event in hooks)
            assert [
                event["context_status"]
                for event in hooks
                if event["hook"] == "proxy_failure"
            ] == ([] if success else [statuses[0]]), hooks
            assert counts["log_success"] == int(success), hooks
            expected: list[tuple[str, int | None, int]] = [(PRIMARY, None, statuses[0])]
            if fallback and not success:
                expected.append((FALLBACK, 1, statuses[1]))
            failures = [
                event for event in hooks if event["hook"] == "deployment_failure"
            ]
            assert [
                (e["group"], e["depth"], e["context_status"]) for e in failures
            ] == expected, failures
            assert all(e["model_id"] == f"e11-{e['group']}" for e in failures), failures
            logs = [event for event in hooks if event["hook"] == "log_failure"]
            assert [event["context_status"] for event in logs] == [statuses[0]], logs
            assert all(
                event["context_class"] == "BaseLLMException"
                and event["context_status_synthesized"] is False
                and event["context_marker"] == "upstream"
                for event in [*failures, *logs]
            ), hooks
            if success:
                logged = next(
                    event for event in hooks if event["hook"] == "log_success"
                )
                assert (logged["group"], logged["model_id"]) == (
                    FALLBACK,
                    f"e11-{FALLBACK}",
                )
            assert response.status_code == (
                200 if success else 429 if statuses[0] == 429 else 500
            )
            if success and stream:
                assert events[-1]["type"] == "message_stop"
                assert events[0]["message"]["model"] == "router/auto"
                assert events[2]["delta"]["text"] == f"served {MODELS[FALLBACK]}"
            elif success:
                assert response.json()["model"] == MODELS[FALLBACK]
    print(
        f"{len(journal)} signal cases recorded; 12 pre-open cases verified", flush=True
    )


async def tool_loop(client, label):
    initial = request(label)
    async with client.stream("POST", "/v1/messages", json=initial) as first:
        first.raise_for_status()
        tool = None
        t0 = None
        async for event in sse_events(first):
            if event["type"] == "content_block_start":
                tool = event["content_block"]
            if event["type"] == "message_stop":
                assert tool is not None and tool == TOOL and t0 is None
                t0 = monotonic_ns()
                history = initial["messages"] + [
                    {"role": "assistant", "content": [tool]},
                    {
                        "role": "user",
                        "content": [
                            {
                                "type": "tool_result",
                                "tool_use_id": tool["id"],
                                "content": "ok",
                            }
                        ],
                    },
                ]
                async with client.stream(
                    "POST", "/v1/messages", json=request(label, history=history)
                ) as second:
                    second.raise_for_status()
                    assert [ev["type"] async for ev in sse_events(second)][
                        -1
                    ] == "message_stop"
    assert t0 is not None, label
    return t0


async def latency(client, probe, work):
    rows = []
    for concurrency in (1, LOADED_LOOPS):
        prefix = f"lag-{concurrency}"

        async def lane(worker, concurrency, prefix):
            samples = []
            for i in range(1 + 1000 // concurrency):
                label = f"{prefix}-{worker}-{i}"
                samples.append((label, await tool_loop(client, label)))
            return samples

        runs = await asyncio.gather(
            *(lane(i, concurrency, prefix) for i in range(concurrency))
        )
        expected = {
            (label, count) for run in runs for label, _ in run for count in (1, 3)
        }
        try:
            async with asyncio.timeout(15):
                while not expected.issubset(Stub.outcome):
                    await asyncio.sleep(0.001)
                await probe.queue.join()
        except TimeoutError as exc:
            missing = expected.difference(Stub.outcome)
            raise RuntimeError(
                f"c={concurrency} missing outcomes={Counter(count for _, count in missing)} "
                f"sent={probe.sent} peak={probe.peak} drops={probe.dropped} pending={probe.queue.qsize()}"
            ) from exc
        assert probe.dropped == 0
        assert probe.sent == len(Stub.outcome)
        batch = []
        for run in runs:
            for label, t0 in run[1:]:  # One warmup per lane.
                t1, t2 = Stub.outcome[label, 1]
                t3 = Stub.route[label, 3]
                assert t2 >= t1 and t3 >= t0
                batch.append((concurrency, label, t0, t1, t2, t3))
        rows.extend(batch)
        delta = sorted((t2 - t3) / 1e6 for _, _, _, _, t2, t3 in batch)
        assert len(delta) == 1000
        quantiles = [delta[math.ceil(p * len(delta)) - 1] for p in (0.5, 0.95, 0.99, 1)]
        print(
            f"loopback c={concurrency} n={len(delta)} p50/p95/p99/max ms="
            + "/".join(f"{q:.3f}" for q in quantiles)
            + f" route-first={sum(x > 0 for x in delta)} >400ms={sum(x > 400 for x in delta)}",
            flush=True,
        )
    print(
        f"queue: workers={OUTCOME_WORKERS} sent={probe.sent}, dropped={probe.dropped}, peak={probe.peak}",
        flush=True,
    )
    (work / "timings.tsv").write_text(
        "concurrency\tlabel\tt0_ns\tt1_ns\tt2_ns\tt3_ns\n"
        + "".join("\t".join(map(str, row)) + "\n" for row in rows)
    )


async def run(work, stub, *, terminal_only=False):
    import httpx
    import uvicorn
    from litellm.proxy.proxy_server import app

    if terminal_only:
        from terminal import probe
    else:
        from probe import probe

    config = work / "proxy.yaml"
    config.write_text(
        json.dumps(
            {
                "model_list": [
                    {
                        "model_name": group,
                        "model_info": {"id": f"e11-{group}"},
                        "litellm_params": {
                            "model": f"anthropic/{model}",
                            "api_base": stub,
                            "api_key": "e11-mock-provider-placeholder",
                            "input_cost_per_token": 0.000001,
                            "output_cost_per_token": 0.000001,
                        },
                    }
                    for group, model in {
                        "router/auto": MODELS["route-b"],
                        **MODELS,
                    }.items()
                ],
                "litellm_settings": {
                    "callbacks": ["terminal.probe" if terminal_only else "probe.probe"],
                    "telemetry": False,
                },
                "general_settings": {"master_key": "e11-mock-master-placeholder"},
                "router_settings": {
                    "num_retries": 0,
                    "disable_cooldowns": True,
                    "max_fallbacks": 1,
                },
            }
        )
    )
    os.environ["CONFIG_FILE_PATH"] = str(config)
    server = uvicorn.Server(
        uvicorn.Config(
            app, host="127.0.0.1", port=0, access_log=False, log_level="warning"
        )
    )
    serving = asyncio.create_task(server.serve())
    try:
        async with asyncio.timeout(15):
            while not server.started:
                if serving.done():
                    await serving
                    raise RuntimeError("proxy exited before startup")
                await asyncio.sleep(0.01)
        port = server.servers[0].sockets[0].getsockname()[1]
        async with (
            httpx.AsyncClient(
                trust_env=False,
                base_url=f"http://127.0.0.1:{port}",
                headers={
                    "x-api-key": "e11-mock-master-placeholder",
                    "anthropic-version": "2023-06-01",
                },
            ) as client,
            httpx.AsyncClient(
                trust_env=False,
                # Retain one connection per active route and outcome sender.
                limits=httpx.Limits(
                    max_keepalive_connections=LOADED_LOOPS + OUTCOME_WORKERS
                ),
            ) as sender,
        ):
            probe.stub = stub
            probe.client = sender
            drains = [
                asyncio.create_task(probe.drain()) for _ in range(OUTCOME_WORKERS)
            ]
            try:
                if terminal_only:
                    from terminal import check

                    await check(client, probe, work, request)
                else:
                    await matrix(client, probe, work)
                    await latency(client, probe, work)
            finally:
                for drain in drains:
                    drain.cancel()
                await asyncio.gather(*drains, return_exceptions=True)
                for drain in drains:
                    if not drain.cancelled():
                        drain.result()
    finally:
        server.should_exit = True
        await serving


def main():
    terminal_only = sys.argv[2:] == ["--terminal-only"]
    if (len(sys.argv) != 2 and not terminal_only) or not Path(sys.argv[1]).is_dir():
        raise SystemExit("usage: run.py EXISTING_EMPTY_SCRATCH_DIR [--terminal-only]")
    work = Path(sys.argv[1]).resolve()
    if any(
        (work / path).exists()
        for path in ("proxy.yaml", "signals.jsonl", "timings.tsv", "terminal.json")
    ):
        raise SystemExit("use a fresh scratch directory")
    assert version("litellm") == "1.109.0"
    os.environ["LITELLM_OFFLINE_MODE"] = "true"
    sys.addaudithook(loopback_only)
    print(
        platform.platform(),
        platform.python_version(),
        {
            name: version(name)
            for name in ("litellm", "litellm-enterprise", "httpx", "uvicorn")
        },
        flush=True,
    )
    with ThreadingHTTPServer(("127.0.0.1", 0), Stub) as listener:
        thread = Thread(target=listener.serve_forever, daemon=True)
        thread.start()
        try:
            asyncio.run(
                run(
                    work,
                    f"http://127.0.0.1:{listener.server_port}",
                    terminal_only=terminal_only,
                )
            )
        finally:
            listener.shutdown()
            thread.join()


if __name__ == "__main__":
    main()
