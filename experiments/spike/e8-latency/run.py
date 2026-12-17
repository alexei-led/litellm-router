"""Measure paired, full-response Messages latency against a loopback mock."""

import argparse
import contextlib
import csv
import json
import math
import os
import secrets
import socket
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import version
from pathlib import Path

import httpx

LOOPBACK = "127.0.0.1"
ENDPOINT = "/v1/messages"
MODEL = "claude-haiku-4-5"
SAMPLES = 1000
WARMUP = 25
TEXT = "The probe succeeded."
TOOL_ID = "toolu_e8_probe"
FIXTURE = {
    "model": MODEL,
    "max_tokens": 64,
    "stream": True,
    "tools": [{"name": "probe", "input_schema": {"type": "object"}}],
    "messages": [
        {"role": "user", "content": [{"type": "text", "text": "Run the probe."}]},
        {
            "role": "assistant",
            "content": [
                {"type": "tool_use", "id": TOOL_ID, "name": "probe", "input": {}}
            ],
        },
        {
            "role": "user",
            "content": [
                {
                    "type": "tool_result",
                    "tool_use_id": TOOL_ID,
                    "content": [{"type": "text", "text": "ok"}],
                }
            ],
        },
    ],
}
BODY = json.dumps(FIXTURE, separators=(",", ":")).encode()
EVENTS = [
    {
        "type": "message_start",
        "message": {
            "id": "msg_e8_mock",
            "type": "message",
            "role": "assistant",
            "model": MODEL,
            "content": [],
            "stop_reason": None,
            "stop_sequence": None,
            "usage": {"input_tokens": 20, "output_tokens": 0},
        },
    },
    {
        "type": "content_block_start",
        "index": 0,
        "content_block": {"type": "text", "text": ""},
    },
    {
        "type": "content_block_delta",
        "index": 0,
        "delta": {"type": "text_delta", "text": TEXT},
    },
    {"type": "content_block_stop", "index": 0},
    {
        "type": "message_delta",
        "delta": {"stop_reason": "end_turn", "stop_sequence": None},
        "usage": {"output_tokens": 4},
    },
    {"type": "message_stop"},
]
REPLY = "".join(
    f"event: {event['type']}\ndata: {json.dumps(event)}\n\n" for event in EVENTS
).encode()


@contextlib.contextmanager
def mock():
    observed = []

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def setup(self):
            # Keep split header/body writes from triggering a delayed ACK on loopback.
            self.request.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
            super().setup()

        def log_message(self, format, *args):
            pass

        def do_POST(self):
            if self.path != ENDPOINT:
                self.send_error(404)
                return
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            observed.append(body)
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(REPLY)))
            self.end_headers()
            self.wfile.write(REPLY)

    with ThreadingHTTPServer((LOOPBACK, 0), Handler) as server:
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            yield f"http://{LOOPBACK}:{server.server_port}", observed
        finally:
            server.shutdown()
            thread.join()


@contextlib.contextmanager
def proxy(upstream: str, work: Path):
    with socket.socket() as listener:
        listener.bind((LOOPBACK, 0))
        port = listener.getsockname()[1]
    config = work / "proxy.json"
    with config.open("x") as file:
        json.dump(
            {
                "model_list": [
                    {
                        "model_name": MODEL,
                        "litellm_params": {
                            "model": f"anthropic/{MODEL}",
                            "api_base": upstream,
                            "api_key": "mock-only",
                        },
                    }
                ],
                "router_settings": {"num_retries": 0, "disable_cooldowns": True},
                "litellm_settings": {"telemetry": False, "callbacks": []},
            },
            file,
        )
    key = f"sk-{secrets.token_urlsafe(24)}"
    env = {
        "PATH": os.environ["PATH"],
        "HOME": str(work),
        "TMPDIR": str(work),
        "LITELLM_MASTER_KEY": key,
        "LITELLM_LOCAL_MODEL_COST_MAP": "True",
        "LITELLM_TELEMETRY": "False",
    }
    url = f"http://{LOOPBACK}:{port}"
    log = work / "proxy.log"
    with log.open("x") as output:
        process = subprocess.Popen(
            [
                str(Path(sys.executable).with_name("litellm")),
                "--config",
                str(config),
                "--host",
                LOOPBACK,
                "--port",
                str(port),
            ],
            env=env,
            stdout=output,
            stderr=output,
        )
        try:
            with httpx.Client(trust_env=False) as health:
                for _ in range(300):
                    if process.poll() is not None:
                        raise RuntimeError(
                            f"Proxy exited {process.returncode}; see {log}"
                        )
                    with contextlib.suppress(httpx.ConnectError):
                        if health.get(f"{url}/health/liveliness").status_code == 200:
                            break
                    time.sleep(0.05)
                else:
                    raise RuntimeError(f"Proxy did not become ready; see {log}")
            yield url, key
        finally:
            process.terminate()
            process.wait()


def request(client: httpx.Client, url: str) -> int:
    start = time.perf_counter_ns()
    response = client.post(url + ENDPOINT, content=BODY)
    elapsed = time.perf_counter_ns() - start
    response.raise_for_status()
    events = [
        json.loads(line[6:])
        for line in response.text.splitlines()
        if line.startswith("data: ")
    ]
    if (
        response.status_code != 200
        or not response.headers.get("content-type", "").startswith("text/event-stream")
        or [event["type"] for event in events] != [event["type"] for event in EVENTS]
        or events[2]["delta"]["text"] != TEXT
    ):
        raise RuntimeError("Unexpected mock response")
    return elapsed


def percentile_ms(values: list[int], quantile: float) -> float:
    return sorted(values)[math.ceil(len(values) * quantile) - 1] / 1_000_000


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--work", type=Path, required=True, help="Fresh scratch directory"
    )
    parser.add_argument(
        "--output", type=Path, required=True, help="New timing TSV path"
    )
    args = parser.parse_args()
    installed = version("litellm")
    if installed != "1.109.0":
        raise RuntimeError(f"Expected LiteLLM 1.109.0, found {installed}")
    work = args.work.resolve()
    work.mkdir()
    headers = {"content-type": "application/json", "anthropic-version": "2023-06-01"}
    rows = []
    with mock() as (direct_url, observed), proxy(direct_url, work) as (proxy_url, key):
        with (
            httpx.Client(trust_env=False, headers=headers) as direct,
            httpx.Client(
                trust_env=False, headers={**headers, "authorization": f"Bearer {key}"}
            ) as via_proxy,
        ):
            for index in range(-WARMUP, SAMPLES):
                if index % 2 == 0:
                    direct_ns = request(direct, direct_url)
                    proxy_ns = request(via_proxy, proxy_url)
                    first = "direct"
                else:
                    proxy_ns = request(via_proxy, proxy_url)
                    direct_ns = request(direct, direct_url)
                    first = "proxy"
                if index >= 0:
                    rows.append(
                        (index + 1, first, direct_ns, proxy_ns, proxy_ns - direct_ns)
                    )
        if len(observed) != 2 * (WARMUP + SAMPLES):
            raise RuntimeError(f"Unexpected mock request count: {len(observed)}")
        for index, body in enumerate(observed):
            if body != FIXTURE:
                changed = sorted(
                    key
                    for key in (body.keys() | FIXTURE.keys())
                    if body.get(key) != FIXTURE.get(key)
                )
                raise RuntimeError(
                    f"Mock request {index + 1} changed fields: {changed}"
                )

    with args.output.open("x", newline="") as file:
        writer = csv.writer(file, delimiter="\t", lineterminator="\n")
        writer.writerow(["pair", "first", "direct_ns", "proxy_ns", "added_ns"])
        writer.writerows(rows)
    print(
        f"LiteLLM {installed}; Python {sys.version.split()[0]}; httpx {version('httpx')}"
    )
    print(
        f"{SAMPLES} measured pairs; {WARMUP} warm-up pairs; {len(observed)} matching mock requests; {len(BODY)}-byte client body"
    )
    for name, column in [("direct", 2), ("proxy", 3), ("added", 4)]:
        values = [row[column] for row in rows]
        print(
            f"{name} (measured): p50={percentile_ms(values, 0.50):.3f} ms p95={percentile_ms(values, 0.95):.3f} ms"
        )


if __name__ == "__main__":
    main()
