"""Scripted Anthropic Messages provider. Only send synthetic request bodies."""

import json
import os
from collections import Counter, deque
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Event, Lock
from time import monotonic_ns, sleep
from typing import ClassVar
from urllib.parse import parse_qs, urlsplit
from uuid import uuid4

SCRIPT = Path(__file__).with_name("script.json")
USAGE = {
    "input_tokens": 10,
    "output_tokens": 4,
    "cache_creation_input_tokens": 3,
    "cache_read_input_tokens": 2,
}


def events(message):
    yield "message_start", {"message": {**message, "content": [], "stop_reason": None}}
    for index, block in enumerate(message["content"]):
        kind = block["type"]
        if kind == "tool_use":
            start = {**block, "input": {}}
            delta = {
                "type": "input_json_delta",
                "partial_json": json.dumps(block["input"]),
            }
        else:
            start = {"type": kind, kind: ""}
            delta = {"type": f"{kind}_delta", kind: block[kind]}
        yield "content_block_start", {"index": index, "content_block": start}
        yield "content_block_delta", {"index": index, "delta": delta}
        if kind == "thinking":
            yield (
                "content_block_delta",
                {
                    "index": index,
                    "delta": {
                        "type": "signature_delta",
                        "signature": block["signature"],
                    },
                },
            )
        yield "content_block_stop", {"index": index}
    yield (
        "message_delta",
        {
            "delta": {"stop_reason": message["stop_reason"], "stop_sequence": None},
            "usage": {"output_tokens": message["usage"]["output_tokens"]},
        },
    )
    yield "message_stop", {}


def openai_reply(path, model, text):
    if path == "v1/chat/completions":
        return {
            "id": "chatcmpl-fixture",
            "object": "chat.completion",
            "created": 1,
            "model": model,
            "choices": [
                {
                    "index": 0,
                    "finish_reason": "stop",
                    "message": {"role": "assistant", "content": text},
                }
            ],
            "usage": {"prompt_tokens": 10, "completion_tokens": 4, "total_tokens": 14},
        }
    return {
        "id": "resp_fixture",
        "object": "response",
        "created_at": 1,
        "status": "completed",
        "model": model,
        "output": [
            {
                "id": "msg_fixture",
                "type": "message",
                "role": "assistant",
                "status": "completed",
                "content": [{"type": "output_text", "text": text, "annotations": []}],
            }
        ],
        "usage": {"input_tokens": 10, "output_tokens": 4, "total_tokens": 14},
    }


DIAGNOSE = os.getenv("R1_DIAGNOSE") == "1"
TRACE_PROVIDER = DIAGNOSE and os.getenv("R1_PROVIDER") == "1"
MODELS = ("synthetic-adaptive", "claude-opus-5-5", "claude-sonnet-5-5")
EFFORTS = ("none", "minimal", "low", "medium", "high", "xhigh", "max")


def selected_value(value, allowed):
    if value is None:
        return None
    return value if isinstance(value, str) and value in allowed else "other"


def request_shape(body, body_bytes, leg):
    output = body.get("output_config")
    thinking = body.get("thinking")
    if isinstance(thinking, dict):
        budget = thinking.get("budget_tokens")
        thinking = {
            "type": selected_value(
                thinking.get("type"), ("enabled", "disabled", "adaptive")
            ),
            "budget_tokens": budget if type(budget) is int else None,
        }
    elif thinking is not None:
        thinking = "other"
    return {
        "leg": selected_value(leg, ("A", "B", "C", "O")),
        "model": selected_value(body.get("model"), MODELS),
        "body_bytes": body_bytes,
        "effort": selected_value(
            output.get("effort") if isinstance(output, dict) else None, EFFORTS
        ),
        "reasoning_effort": selected_value(body.get("reasoning_effort"), EFFORTS),
        "thinking": thinking,
    }


class Provider(BaseHTTPRequestHandler):
    stats_lock = Lock()
    stats: ClassVar[Counter] = Counter()
    traces: ClassVar[deque] = deque(maxlen=32_768)
    trace: dict | None = None

    def observe(self, key):
        with self.stats_lock:
            self.stats[key] += 1

    def send_response(self, code, message=None):
        if self.trace is not None:
            self.trace.update(
                status=code, respond_ns=monotonic_ns() - self.trace["start"]
            )
        if getattr(self, "diagnose_call", False):
            self.observe(f"status_{code}")
        super().send_response(code, message)

    lock = Lock()
    actions: ClassVar[dict] = {}
    calls: ClassVar[deque] = deque(maxlen=256)
    release = Event()
    sequence = 0

    def log_message(self, format, *args):
        pass

    def do_GET(self):
        url = urlsplit(self.path)
        if (
            DIAGNOSE
            and self.client_address[0] == "127.0.0.1"
            and url.path == "/_fixture/r1-stats"
        ):
            with self.stats_lock:
                stats = dict(self.stats)
            self.send_json(
                200,
                {
                    "accept_backlog": ThreadingHTTPServer.request_queue_size,
                    "counts": stats,
                },
            )
            return
        if (
            TRACE_PROVIDER
            and self.client_address[0] == "127.0.0.1"
            and url.path == "/_fixture/r1-provider-traces"
        ):
            with self.stats_lock:
                snapshot = {
                    "traces": list(self.traces),
                    "drops": self.stats["provider_trace_drops"],
                }
            self.send_json(200, snapshot)
            return
        if url.path == "/_fixture/records":
            after = parse_qs(url.query).get("after", [None])[0]
            try:
                after = None if after is None else int(after)
            except ValueError:
                self.send_error(400)
                return
            with self.lock:
                cursor = self.sequence
                if after is None:
                    records = []
                elif cursor - len(self.calls) <= after <= cursor:
                    records = [row for row in self.calls if row["seq"] > after]
                else:
                    records = None
            # A stale cursor must not turn a truncated history into a passing check.
            if records is None:
                self.send_error(409, "fixture record cursor out of range")
            else:
                self.send_json(200, {"cursor": cursor, "records": records})
            return
        if self.path != "/healthz":
            self.send_error(404)
            return
        self.send_response(204)
        self.end_headers()

    def do_POST(self):
        self.diagnose_call = DIAGNOSE and not self.path.startswith("/_fixture/")
        if not self.diagnose_call:
            self.post()
            return
        if TRACE_PROVIDER:
            slot = self.headers.get("x-r1-provider-slot", "")
            if slot.isascii() and slot.isdecimal() and len(slot) <= 8:
                self.trace = {"slot": int(slot), "start": monotonic_ns()}
        self.observe("started")
        try:
            self.post()
        except OSError as error:
            kind = (
                "disconnect"
                if isinstance(error, (BrokenPipeError, ConnectionResetError))
                else "os_error"
            )
            self.observe(kind)
            raise
        finally:
            if self.trace is not None:
                self.trace["finished_ns"] = monotonic_ns() - self.trace.pop("start")
                with self.stats_lock:
                    if len(self.traces) == self.traces.maxlen:
                        self.stats["provider_trace_drops"] += 1
                    self.traces.append(self.trace)
                self.trace = None
            self.observe("finished")

    def post(self):
        body_bytes = int(self.headers["Content-Length"])
        body = json.loads(self.rfile.read(body_bytes))
        if self.path == "/_fixture/release":
            with self.lock:
                self.release.set()
            self.send_json(200, {})
            return
        if self.path == "/_fixture/script":
            if not isinstance(body, dict) or not all(
                isinstance(v, dict) for v in body.values()
            ):
                self.send_error(400)
                return
            with self.lock:
                self.release.set()
                type(self).release = Event()
                type(self).actions = body
                self.calls.clear()
                cursor = self.sequence
            self.send_json(200, {"cursor": cursor})
            return
        leg, _, path = self.path.removeprefix("/").partition("/")
        with self.lock:
            script = {"O": {}, **json.loads(SCRIPT.read_text()), **self.actions}
            release = self.release
            action = script.get(leg, {})
            # A streamed tool request must not repeat when the client posts the result.
            if action.get("once") and path == "v1/messages":
                self.actions.pop(leg, None)
            known_path = path in {"v1/messages", "v1/messages/count_tokens"} or (
                leg == "O" and path in {"v1/chat/completions", "v1/responses"}
            )
            status = action.get("status", 200) if leg in script and known_path else 404
            text = action.get("text", f"served {leg}")
            usage = {**USAGE, **action.get("usage", {})}
            type(self).sequence += 1
            record = {"seq": self.sequence, "path": self.path, "status": status}
            if os.environ.get("FIXTURE_LOG_BODY", "1") == "1":
                record["client_oauth"] = (
                    self.headers.get("Authorization", "")
                    .lower()
                    .startswith("bearer sk-ant-oat")
                )
                record["client_api_key"] = (
                    self.headers.get("x-api-key") == "fixture-client-api-key"
                )
                record["deployment_api_key"] = (
                    self.headers.get("x-api-key") == "fake-provider-placeholder"
                )
                record["oauth_beta"] = "oauth-2025-04-20" in self.headers.get(
                    "anthropic-beta", ""
                ).split(",")
                record["body"] = body
            self.calls.append(record)
        delay_ms = action.get("delay_ms", 0)
        if self.trace is not None and isinstance(body, dict):
            self.trace.update(request_shape(body, body_bytes, leg), delay_ms=delay_ms)
        sleep(delay_ms / 1000)
        if status != 200:
            self.send_json(
                status,
                {
                    "type": "error",
                    "error": {
                        "type": {
                            529: "overloaded_error",
                            400: "invalid_request_error",
                        }.get(status, "api_error"),
                        # LiteLLM logs upstream error bodies. Keep reply text out of them.
                        "message": {
                            529: "fixture provider overloaded",
                            400: "synthetic invalid request",
                        }.get(status, "fixture provider error"),
                    },
                },
            )
            return
        if action.get("gate") == "reply" and not release.wait(10):
            self.send_error(504)
            return
        if leg == "O":
            self.send_json(status, openai_reply(path, body["model"], text))
            return
        if path.endswith("/count_tokens"):
            self.send_json(status, {"input_tokens": usage["input_tokens"]})
            return
        message = {
            "id": f"msg_{uuid4().hex}",
            "type": "message",
            "role": "assistant",
            "model": body["model"],
            "content": action.get("content", [{"type": "text", "text": text}]),
            "stop_reason": action.get("stop_reason", "end_turn"),
            "stop_sequence": None,
            "usage": usage,
        }
        if "thinking" in action:
            message["content"].insert(
                0,
                {
                    "type": "thinking",
                    "thinking": action["thinking"],
                    "signature": "fixture-signature",
                },
            )
        if body.get("stream") is True:
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            try:
                for event, fields in events(message):
                    if event == "message_delta":
                        if action.get("gate") == "terminal" and not release.wait(10):
                            break
                        if action.get("sse_error"):
                            self.send_event(
                                "error",
                                {
                                    "error": {
                                        "type": "overloaded_error",
                                        "message": "fixture provider interrupted SSE",
                                    },
                                },
                            )
                            break
                    if event == "message_stop" and (fault := action.get("stop_fault")):
                        stop = b'event: message_stop\ndata: {"type":"message_stop"}\n\n'
                        self.wfile.write(
                            {
                                "malformed": stop.replace(
                                    b'"message_stop"', b'"message_delta"'
                                ),
                                "truncated": stop[:-1],
                                "repeated": stop + stop,
                            }[fault]
                        )
                        break
                    self.send_event(event, fields)
            except (BrokenPipeError, ConnectionResetError):
                if self.diagnose_call:
                    self.observe("disconnect")
        else:
            self.send_json(status, message)

    def send_event(self, event, fields):
        payload = json.dumps({"type": event, **fields})
        self.wfile.write(f"event: {event}\ndata: {payload}\n\n".encode())
        self.wfile.flush()

    def send_json(self, status, body):
        payload = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


if __name__ == "__main__":
    if DIAGNOSE and (backlog := os.getenv("R1_FIXTURE_BACKLOG")):
        ThreadingHTTPServer.request_queue_size = int(backlog)
    ThreadingHTTPServer(("0.0.0.0", 8000), Provider).serve_forever()
