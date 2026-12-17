"""Run E10 against the pinned stock proxy and loopback-only dependencies."""

import json
import os
import select
import socket
import subprocess
import sys
import threading
import time
from collections.abc import Callable, Generator
from contextlib import ExitStack, contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import version
from pathlib import Path
from secrets import token_hex
from typing import Any, ClassVar
from urllib.error import HTTPError
from urllib.request import Request, urlopen

SLOW_SAMPLES = 20
CLIENT_LIMIT_MS = 450
DEPLOYMENT = "claude-haiku-4-5"
REDIS_IMAGE = "redis:7.4-alpine"
REJECTION = "E10 mock A rejected the request"
ERROR = {
    "type": "error",
    "error": {"type": "invalid_request_error", "message": REJECTION},
}
MESSAGE = {
    "id": "msg_e10",
    "type": "message",
    "role": "assistant",
    "model": DEPLOYMENT,
    "content": [],
    "stop_reason": None,
    "stop_sequence": None,
    "usage": {"input_tokens": 1, "output_tokens": 0},
}
TEXT = {"type": "text", "text": "mock A"}


class Endpoint(BaseHTTPRequestHandler):
    def log_message(self, format: str, *args: Any) -> None:
        pass

    def read_body(self) -> bytes:
        return self.rfile.read(int(self.headers["Content-Length"]))

    def reply(
        self, status: int, body: bytes, media_type: str = "application/json"
    ) -> None:
        self.send_response(status)
        self.send_header("Content-Type", media_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def sse() -> bytes:
    events = [
        {"type": "message_start", "message": MESSAGE},
        {"type": "content_block_start", "index": 0, "content_block": TEXT},
        {"type": "content_block_stop", "index": 0},
        {
            "type": "message_delta",
            "delta": {"stop_reason": "end_turn"},
            "usage": {"output_tokens": 1},
        },
        {"type": "message_stop"},
    ]
    return "".join(
        f"event: {e['type']}\ndata: {json.dumps(e)}\n\n" for e in events
    ).encode()


class Provider(Endpoint):
    hits: ClassVar[list[tuple[str, bytes, int]]] = []
    reject = False

    def do_POST(self) -> None:
        body = self.read_body()
        status = 400 if self.reject else 200
        self.hits.append((self.path, body, status))
        if self.path != "/a/v1/messages":
            self.reply(500, b'{"error":"unexpected provider hop"}')
        elif self.reject:
            self.reply(status, encode(ERROR))
        elif json.loads(body).get("stream"):
            self.reply(status, sse(), "text/event-stream")
        else:
            self.reply(
                status,
                encode({**MESSAGE, "content": [TEXT], "stop_reason": "end_turn"}),
            )


def encode(data: Any) -> bytes:
    return json.dumps(data, separators=(",", ":")).encode()


def redis_ping(port: int) -> bytes:
    with socket.create_connection(("127.0.0.1", port), timeout=0.025) as sock:
        sock.sendall(b"*1\r\n$4\r\nPING\r\n")
        with sock.makefile("rb") as reader:
            return reader.readline(64)


def serve_sidecar(mode: str, redis_port: int) -> None:
    class Sidecar(Endpoint):
        def do_POST(self) -> None:
            self.read_body()
            assert self.path == "/v1/route"
            started = time.perf_counter()
            if mode == "slow":
                print("sidecar slow: received POST; sleeping 2 s", flush=True)
                time.sleep(2)
            if mode == "error":
                status, detail = 503, "injected_unavailable"
            else:
                try:
                    if redis_ping(redis_port) != b"+PONG\r\n":
                        raise ConnectionError("no PONG")
                    status, detail = 200, "redis_pong"
                except OSError as exc:
                    status, detail = 503, type(exc).__name__
            print(
                f"sidecar {mode}: HTTP {status} {detail} {(time.perf_counter() - started) * 1000:.2f} ms",
                flush=True,
            )
            try:
                self.reply(status, encode({"result": detail}))
            except (BrokenPipeError, ConnectionResetError):
                pass  # The client has already met its deadline.

    with ThreadingHTTPServer(("127.0.0.1", 0), Sidecar) as server:
        print(server.server_port, flush=True)
        server.serve_forever()


@contextmanager
def sidecar(mode: str, redis_port: int) -> Generator[str]:
    with subprocess.Popen(
        [sys.executable, "-Bu", __file__, "--sidecar", mode, str(redis_port)],
        stdout=subprocess.PIPE,
        text=True,
    ) as process:
        assert process.stdout is not None
        try:
            if not select.select([process.stdout], [], [], 5)[0]:
                raise TimeoutError("sidecar startup")
            port = int(process.stdout.readline())
            yield f"http://127.0.0.1:{port}/v1/route"
        finally:
            process.terminate()
            output, _ = process.communicate(timeout=5)
            print(output, end="", flush=True)


def docker(*args: str, env: dict[str, str]) -> str:
    return subprocess.check_output(
        ["docker", *args], env=env, text=True, timeout=15
    ).strip()


def local_only(event: str, args: tuple[Any, ...]) -> None:
    host = None
    if event == "socket.connect" and isinstance(args[1], tuple):
        host = args[1][0]
    if event == "socket.getaddrinfo":
        host = args[0]
    if host not in (None, "127.0.0.1", "::1", "localhost"):
        raise RuntimeError("E10 blocks non-loopback sockets")


def run_matrix(
    config: Path, upstream: str, redis_port: int, stop_redis: Callable[[], None]
) -> bool:
    os.environ.clear()
    master_key = "sk-" + token_hex(24)
    os.environ.update(
        CONFIG_FILE_PATH=str(config),
        LITELLM_MASTER_KEY=master_key,
        LITELLM_LOCAL_MODEL_COST_MAP="True",
        LITELLM_TELEMETRY="False",
        PYTHON_DOTENV_DISABLED="1",
        TMPDIR=str(config.parent),
    )
    sys.addaudithook(local_only)
    import litellm
    from e10_adapter import ALIAS, ROUTE_TIMEOUT, adapter
    from fastapi.testclient import TestClient
    from litellm.proxy.proxy_server import app

    assert version("litellm") == "1.109.0"
    print(f"litellm={version('litellm')}", flush=True)
    config.write_text(
        json.dumps(
            {
                "model_list": [
                    {
                        "model_name": alias,
                        "litellm_params": {
                            "model": f"anthropic/{model}",
                            "api_base": f"{upstream}/{path}",
                            "api_key": "mock-only",
                            "input_cost_per_token": 1e-6,
                            "output_cost_per_token": 1e-6,
                        },
                    }
                    for alias, model, path in [
                        (ALIAS, DEPLOYMENT, "a"),
                        ("route-b", "claude-sonnet-4-6", "b"),
                    ]
                ],
                "litellm_settings": {
                    "callbacks": ["e10_adapter.adapter"],
                    "telemetry": False,
                },
                "router_settings": {"num_retries": 0, "disable_cooldowns": True},
            }
        )
    )

    def body(stream: bool) -> bytes:
        return encode(
            {
                "model": ALIAS,
                "max_tokens": 32,
                "stream": stream,
                "system": "retain me",
                "messages": [{"role": "user", "content": "E10"}],
            }
        )

    statuses: list[bool] = []
    baseline: dict[bool, object] = {}
    error_baseline: dict[bool, bytes] = {}
    with TestClient(app, raise_server_exceptions=False) as proxy, ExitStack() as stack:
        assert proxy.portal is not None
        stack.callback(proxy.portal.call, adapter.client.aclose)

        def request(
            case: str, stream: bool, mode: str, url: str = "", reject: bool = False
        ) -> dict[str, Any]:
            adapter.mode, adapter.route_url = mode, url
            adapter.route_ms, adapter.fault = 0.0, ""
            count, calls = adapter.unverified_alias_passthrough, adapter.route_calls
            Provider.hits.clear()
            Provider.reject = reject
            sent = body(stream)
            start = time.perf_counter()
            with proxy.stream(
                "POST",
                "/v1/messages",
                content=sent,
                headers={
                    "Authorization": f"Bearer {master_key}",
                    "Content-Type": "application/json",
                },
            ) as response:
                headers_ms = (time.perf_counter() - start) * 1000
                response.read()
            elapsed_ms = (time.perf_counter() - start) * 1000
            hits = [
                (path, json.loads(raw)["model"], status)
                for path, raw, status in Provider.hits
            ]
            raw = Provider.hits[0][1] if len(hits) == 1 else None
            expected = {**json.loads(sent), "model": DEPLOYMENT}
            result = {
                "case": case,
                "stream": stream,
                "status": response.status_code,
                "headers_ms": round(headers_ms, 3),
                "elapsed_ms": round(elapsed_ms, 3),
                "route_ms": round(adapter.route_ms, 3),
                "fault": adapter.fault,
                "count": adapter.unverified_alias_passthrough - count,
                "calls": adapter.route_calls - calls,
                "hits": hits,
                "raw_equal": raw == sent,
                "json_equal_after_alias": raw is not None
                and json.loads(raw) == expected,
                "baseline_json_equal": stream in baseline
                and raw is not None
                and json.loads(raw) == baseline[stream],
                "sent": sent.decode(),
                "upstream": raw.decode() if raw is not None else None,
                "error_body": response.text if response.is_error else None,
                "raw_error_equal": response.content == encode(ERROR)
                if reject
                else None,
                "baseline_error_equal": response.content == error_baseline.get(stream)
                if reject
                else None,
                "stream_complete": "event: message_stop" in response.text
                if stream and not response.is_error
                else None,
            }
            print(json.dumps(result), flush=True)
            return result

        def test(
            case: str, mode: str, fault: str, url: str = "", reject: bool = False
        ) -> None:
            for stream in (False, True):
                result = request(case, stream, mode, url, reject)
                expected_status = 400 if reject else 200
                functional = (
                    result["status"] == expected_status
                    and result["hits"]
                    == [("/a/v1/messages", DEPLOYMENT, expected_status)]
                    and result["baseline_json_equal"]
                    and result["count"] == 1
                    and result["calls"] == int(bool(url))
                    and result["fault"] == fault
                    and (not stream or reject or result["stream_complete"])
                    and (
                        not reject
                        or (
                            REJECTION in result["error_body"]
                            and result["baseline_error_equal"]
                        )
                    )
                )
                within_deadline = result["elapsed_ms"] <= CLIENT_LIMIT_MS
                if mode == "escaped":
                    # Negative control: an exception escaping the hook violates the contract.
                    passed = (
                        result["status"] == 500
                        and "E10 escaped pre-call fault" in result["error_body"]
                        and not result["hits"]
                        and result["calls"] == result["count"] == 0
                    )
                else:
                    passed = functional and within_deadline
                print(
                    json.dumps(
                        {
                            "check": case,
                            "stream": stream,
                            "client_limit_ms": CLIENT_LIMIT_MS,
                            "functionally_unchanged": functional,
                            "within_deadline": within_deadline,
                            "negative_control": mode == "escaped",
                            "passed": passed,
                        }
                    ),
                    flush=True,
                )
                statuses.append(passed)

        # Keep the same warmed app and deployments, but remove the adapter from
        # every callback list for the control batch. If it runs, it raises.
        callback_lists = (
            litellm.callbacks,
            litellm.input_callback,
            litellm.success_callback,
            litellm.failure_callback,
            litellm._async_success_callback,
            litellm._async_failure_callback,
        )
        saved_callbacks = [items.copy() for items in callback_lists]
        assert adapter in litellm.callbacks
        litellm.logging_callback_manager.remove_callback_from_all_lists(adapter)
        assert all(adapter not in items for items in callback_lists)
        print(
            f"no-adapter control: callback removed; route_timeout_ms={ROUTE_TIMEOUT * 1000:.0f}",
            flush=True,
        )
        for stream in (False, True):
            warmup = request("warmup", stream, "escaped")
            baseline[stream] = json.loads(warmup["upstream"])
            for _ in range(SLOW_SAMPLES):
                sample = request("baseline", stream, "escaped")
                assert (
                    sample["status"] == 200
                    and sample["hits"] == [("/a/v1/messages", DEPLOYMENT, 200)]
                    and sample["baseline_json_equal"]
                    and sample["calls"] == sample["count"] == 0
                ), sample
                assert not stream or sample["stream_complete"], sample
            rejected = request("baseline-400", stream, "escaped", reject=True)
            assert rejected["status"] == 400 and REJECTION in rejected["error_body"], (
                rejected
            )
            assert rejected["hits"] == [("/a/v1/messages", DEPLOYMENT, 400)], rejected
            assert (
                rejected["baseline_json_equal"]
                and rejected["calls"] == rejected["count"] == 0
            ), rejected
            error_baseline[stream] = rejected["error_body"].encode()
        for items, saved in zip(callback_lists, saved_callbacks, strict=True):
            items[:] = saved
        assert adapter in litellm.callbacks

        test("1-escaped", "escaped", "InjectedFault")
        test("1-caught", "caught", "InjectedFault")
        with (
            sidecar("redis", redis_port) as url,
            urlopen(Request(url, data=b"{}"), timeout=1) as response,
        ):
            assert response.status == 200
        test("2-stopped", "remote", "ConnectError", url)

        with sidecar("slow", redis_port) as url:
            for _ in range(SLOW_SAMPLES):
                test("3-slow", "slow", "TimeoutError", url)
            # Let the last delayed replies finish outside the timed requests.
            time.sleep(2)

        with sidecar("redis", redis_port) as url:
            with urlopen(Request(url, data=b"{}"), timeout=1) as response:
                assert response.status == 200
            stop_redis()
            try:
                with urlopen(Request(url, data=b"{}"), timeout=1):
                    raise AssertionError("Redis stop did not produce HTTP 503")
            except HTTPError as exc:
                with exc:
                    assert exc.code == 503, exc
            test("4-redis", "remote", "HTTPStatusError:503", url)

        with sidecar("error", redis_port) as url:
            test("5-upstream-400", "remote", "HTTPStatusError:503", url, reject=True)

    return all(statuses)


def main(scratch: Path) -> int:
    env = dict(os.environ)
    container = docker(
        "run",
        "--pull=never",
        "--detach",
        "--rm",
        "-p",
        "127.0.0.1::6379",
        REDIS_IMAGE,
        "redis-server",
        "--save",
        "",
        "--appendonly",
        "no",
        env=env,
    )
    stopped = False

    def stop_redis() -> None:
        nonlocal stopped
        docker("stop", "--time", "1", container, env=env)
        stopped = True

    try:
        binding = docker("port", container, "6379/tcp", env=env)
        host, port = binding.rsplit(":", 1)
        assert host == "127.0.0.1", binding
        redis_port = int(port)
        deadline = time.monotonic() + 5
        while True:
            try:
                if redis_ping(redis_port) == b"+PONG\r\n":
                    break
            except OSError:
                pass
            if time.monotonic() >= deadline:
                raise TimeoutError("Redis did not return PONG on loopback")
            time.sleep(0.05)
        print(f"redis: {REDIS_IMAGE} PONG on loopback", flush=True)
        with ThreadingHTTPServer(("127.0.0.1", 0), Provider) as server:
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                passed = run_matrix(
                    scratch / "e10-config.yaml",
                    f"http://127.0.0.1:{server.server_port}",
                    redis_port,
                    stop_redis,
                )
            finally:
                server.shutdown()
                thread.join()
        print(f"E10 amended gate: {'PASS' if passed else 'FAIL'}", flush=True)
        return 0 if passed else 1
    finally:
        if not stopped:
            stop_redis()


if __name__ == "__main__":
    if sys.argv[1] == "--sidecar":
        serve_sidecar(sys.argv[2], int(sys.argv[3]))
    else:
        sys.exit(main(Path(sys.argv[1]).resolve(strict=True)))
