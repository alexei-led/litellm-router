"""Run the pinned proxy against loopback-only mock endpoints."""

import argparse
import concurrent.futures
import contextlib
import hashlib
import importlib.metadata
import json
import os
import secrets
import socket
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import httpx
from state import Service, canonical

ROOT = Path(__file__).resolve().parent
TOOL_IDS = ["toolu_z_first", "toolu_a_second"]
TEXT = "λ" * 510 + "abc" + "x" * 50
MODEL = {"a": "claude-haiku-4-5", "b": "claude-sonnet-4-6"}


def fixture(role, text):
    return {"role": role, "content": [{"type": "text", "text": text}]}


def events(arm, first):
    yield {
        "type": "message_start",
        "message": {
            "id": "msg_mock",
            "type": "message",
            "role": "assistant",
            "model": MODEL[arm],
            "content": [],
            "stop_reason": None,
            "stop_sequence": None,
            "usage": {"input_tokens": 20, "output_tokens": 0},
        },
    }
    blocks = (
        (
            [{"type": "text", "text": "fixture"}]
            + [
                {"type": "tool_use", "id": tool_id, "name": "probe", "input": {}}
                for tool_id in TOOL_IDS
            ]
        )
        if first
        else [
            {"type": "text", "text": TEXT[:280]},
            {"type": "text", "text": TEXT[280:]},
        ]
    )
    for index, block in enumerate(blocks):
        if block["type"] == "text":
            start = {"type": "text", "text": ""}
            deltas = [{"type": "text_delta", "text": block["text"]}]
        else:
            start = block
            deltas = [
                {"type": "input_json_delta", "partial_json": "{"},
                {"type": "input_json_delta", "partial_json": "}"},
            ]
        yield {"type": "content_block_start", "index": index, "content_block": start}
        for delta in deltas:
            yield {"type": "content_block_delta", "index": index, "delta": delta}
        yield {"type": "content_block_stop", "index": index}
    yield {
        "type": "message_delta",
        "delta": {
            "stop_reason": "tool_use" if first else "end_turn",
            "stop_sequence": None,
        },
        "usage": {"output_tokens": 9},
    }
    yield {"type": "message_stop"}


@contextlib.contextmanager
def server(handler):
    with ThreadingHTTPServer(("127.0.0.1", 0), handler) as listener:
        thread = threading.Thread(target=listener.serve_forever, daemon=True)
        thread.start()
        try:
            yield f"http://127.0.0.1:{listener.server_port}"
        finally:
            listener.shutdown()
            thread.join()


def handler(service):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, format, *args):
            pass

        def reply(self, status, body=None, content_type="application/json"):
            self.send_response(status)
            self.send_header("Content-Type", content_type)
            if body is not None:
                self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            if body is not None:
                self.wfile.write(body)

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            if self.path == "/v1/route":
                self.reply(200, canonical(service.route(**body)))
                return
            if self.path in {"/v1/outcome", "/v1/attempt"}:
                try:
                    duplicate = service.report(self.path.rsplit("/", 1)[1], **body)
                except ValueError:
                    self.reply(400)
                    return
                if duplicate:
                    receipt, outcome = duplicate
                    service.report("outcome", receipt, "replay", **outcome)
                self.reply(204)
                return
            arm, *path = self.path.strip("/").split("/")
            if arm not in MODEL or path != ["v1", "messages"]:
                self.reply(404)
                return
            first = len(body["messages"]) == 1
            session = body["messages"][0]["content"][0]["text"]
            status = (
                529
                if first and arm == "a" and session.startswith("fallback")
                else 400
                if session == "failure"
                else 200
            )
            with service.lock:
                service.emit(
                    event="provider",
                    session=session,
                    arm=arm,
                    first=first,
                    status=status,
                )
            if status != 200:
                self.reply(
                    status,
                    canonical(
                        {
                            "type": "error",
                            "error": {
                                "type": "overloaded_error"
                                if status == 529
                                else "invalid_request_error",
                                "message": "mock",
                            },
                        }
                    ),
                )
                return
            self.reply(200, content_type="text/event-stream")
            for event in events(arm, first):
                self.wfile.write(
                    b"event: "
                    + event["type"].encode()
                    + b"\ndata: "
                    + canonical(event)
                    + b"\n\n"
                )
                self.wfile.flush()

    return Handler


def wait_for(check, diagnostic):
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        if check():
            return
        time.sleep(0.01)
    raise RuntimeError(diagnostic)


@contextlib.contextmanager
def proxy(base, work, replica, key):
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    config = work / f"proxy-{replica}.json"
    config.write_bytes(
        canonical(
            {
                "model_list": [
                    {
                        "model_name": name,
                        "litellm_params": {
                            "model": f"anthropic/{MODEL[arm]}",
                            "api_base": f"{base}/{arm}",
                            "api_key": "mock-only",
                        },
                        "model_info": {"id": name},
                    }
                    for name, arm in [
                        ("router/auto", "a"),
                        ("route-a", "a"),
                        ("route-b", "b"),
                    ]
                ],
                "litellm_settings": {
                    "callbacks": ["adapter.probe"],
                    "telemetry": False,
                },
                "router_settings": {"num_retries": 0, "disable_cooldowns": True},
            }
        )
    )
    env = {
        k: os.environ[k] for k in ("PATH", "HOME", "TMPDIR", "LANG") if k in os.environ
    }
    env.update(
        E3_SERVICE=base,
        E3_REPLICA=replica,
        LITELLM_MASTER_KEY=key,
        LITELLM_LOCAL_MODEL_COST_MAP="True",
        LITELLM_TELEMETRY="False",
        PYTHONPATH=str(ROOT),
        PYTHONDONTWRITEBYTECODE="1",
    )
    log = work / f"proxy-{replica}.log"
    with log.open("w") as output:
        process = subprocess.Popen(
            [
                str(Path(sys.executable).with_name("litellm")),
                "--config",
                str(config),
                "--host",
                "127.0.0.1",
                "--port",
                str(port),
            ],
            stdout=output,
            stderr=output,
            env=env,
        )
        base = f"http://127.0.0.1:{port}"

        def ready():
            if process.poll() is not None:
                raise RuntimeError(
                    f"proxy {replica} exited {process.returncode}: {log}"
                )
            try:
                return (
                    httpx.get(
                        f"{base}/health/liveliness", timeout=0.5, trust_env=False
                    ).status_code
                    == 200
                )
            except httpx.TransportError:
                return False

        try:
            wait_for(ready, f"proxy {replica} did not start: {log}")
            yield base
        finally:
            process.terminate()
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()


def stream(client, base, session, messages, status=200):
    blocks = []
    stops = 0
    with client.stream(
        "POST",
        f"{base}/v1/messages",
        headers={"x-claude-code-session-id": session},
        json={
            "model": "router/auto",
            "messages": messages,
            "max_tokens": 1024,
            "stream": True,
            "tools": [{"name": "probe", "input_schema": {"type": "object"}}],
        },
    ) as response:
        if response.status_code != status or status != 200:
            assert response.status_code == status, (
                session,
                response.status_code,
                response.read(),
            )
            return None
        for line in response.iter_lines():
            if not line.startswith("data: "):
                continue
            event = json.loads(line[6:])
            match event["type"]:
                case "content_block_start":
                    assert event["index"] == len(blocks)
                    blocks.append(event["content_block"])
                case "content_block_delta":
                    if event["delta"]["type"] == "text_delta":
                        blocks[event["index"]]["text"] += event["delta"]["text"]
                case "message_stop":
                    stops += 1
                case "error":
                    raise RuntimeError(event)
    assert stops == 1, (session, stops)
    return {"role": "assistant", "content": blocks}


def tool_loop(client, base, session, service):
    messages = [fixture("user", session)]
    first = stream(client, base, session, messages)
    assert first is not None
    ids = [block["id"] for block in first["content"] if block["type"] == "tool_use"]
    assert ids == TOOL_IDS
    messages += [
        first,
        {
            "role": "user",
            "content": [
                {"type": "tool_result", "tool_use_id": tool_id, "content": "ok"}
                for tool_id in ids
            ],
        },
    ]
    second = stream(client, base, session, messages)
    assert second is not None
    assert "".join(block["text"] for block in second["content"]) == TEXT
    # Independent client-side expected fingerprints, computed from the received stream.
    with service.lock:
        service.emit(
            event="client",
            session=session,
            count=1,
            fingerprint=hashlib.sha256(canonical(ids)).hexdigest(),
        )
        service.emit(
            event="client",
            session=session,
            count=3,
            fingerprint=hashlib.sha256(TEXT[:512].encode()).hexdigest(),
        )


def drive(service, one, two, loops, key):
    with httpx.Client(
        trust_env=False, timeout=10, headers={"Authorization": f"Bearer {key}"}
    ) as client:
        for index in range(loops):
            tool_loop(client, one, f"natural-{index:03d}", service)
        for session in ("forced", "fallback", "fallback-race", "reverse"):
            tool_loop(client, one, session, service)
        for session, status in [("reject", 200), ("duplicate", 200), ("failure", 400)]:
            stream(client, one, session, [fixture("user", session)], status)
        first = [fixture("user", "overlap")]
        assistant = stream(client, one, "overlap", first)
        wait_for(lambda: "pin" in service.states["overlap"], "seed outcome missing")
        same_ask = first + [assistant, fixture("user", "next ask")]
        with concurrent.futures.ThreadPoolExecutor(max_workers=2) as workers:
            loser = workers.submit(stream, client, one, "overlap", same_ask)
            assert service.overlap.wait(5), "first proxy did not reach begin"
            winner = workers.submit(stream, client, two, "overlap", same_ask)
            winner.result()
            loser.result()
        wait_for(
            lambda: (
                sum(bool(record.get("pin")) for record in service.states.values())
                == loops + 6
                and service.states["reverse"]["pend"] == {}
            ),
            "expected callbacks did not settle",
        )
        # Drain successful callbacks before closing either proxy.
        wait_for(
            lambda: (
                not any(
                    record["pend"]
                    for name, record in service.states.items()
                    if name != "failure"
                )
            ),
            "pending successful calls did not drain",
        )
        wait_for(
            lambda: (
                service.states["failure"]["pend"]
                and service.states["reject"]["pend"] == {}
            ),
            "failure/rejection state missing",
        )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--work", type=Path, required=True)
    parser.add_argument("--loops", type=int, default=200)
    args = parser.parse_args()
    assert importlib.metadata.version("litellm") == "1.109.0"
    args.work.mkdir(parents=True, exist_ok=True)
    with (args.work / "events.jsonl").open("w") as log:
        service = Service(log)
        key = "sk-" + secrets.token_hex(32)
        with (
            server(handler(service)) as base,
            proxy(base, args.work, "1", key) as one,
            proxy(base, args.work, "2", key) as two,
        ):
            drive(service, one, two, args.loops, key)
    print(
        f"Captured {args.loops} natural loops and named cases: {args.work / 'events.jsonl'}"
    )


if __name__ == "__main__":
    main()
