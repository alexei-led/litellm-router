"""Scripted Ollama-API classifier stub. Synthetic answers only.

The router's `ollama` client (catalog `classifier.clients`) posts a chat body to
``/api/chat`` and reads one letter from the top log probabilities. This stub
returns tier ``medium`` after a fixed delay by default. Conformance can
set synthetic answers and read counts. Request text is never logged or stored.
"""

import json
import os
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from threading import Event, Lock
from typing import ClassVar

DELAY_SECONDS = int(os.environ.get("CLASSIFIER_DELAY_MS", "150")) / 1000
MAX_BODY = 1024 * 1024
# A fixed five-letter distribution. C (medium) is the answer; the rest are
# unlikely but valid probabilities after normalization.
TOP_LOGPROBS = (
    {"token": "A", "logprob": -3.0},
    {"token": "B", "logprob": -2.0},
    {"token": "C", "logprob": -0.1},
    {"token": "D", "logprob": -3.0},
    {"token": "E", "logprob": -3.0},
)


class Classifier(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    lock = Lock()
    settings: ClassVar[dict] = {}
    counts: ClassVar[dict] = {"route": 0, "activity": 0, "delivered": 0}
    release = Event()

    def log_message(self, format, *args):
        pass

    def do_GET(self):
        if self.path == "/_fixture/counts":
            with self.lock:
                counts = dict(self.counts)
            self.send_json(counts)
            return
        if self.path != "/healthz":
            self.send_error(404)
            return
        self.send_response(204)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_POST(self):
        if self.path not in {"/api/chat", "/_fixture/script", "/_fixture/release"}:
            self.send_error(404)
            return
        try:
            length = int(self.headers.get("Content-Length", ""))
        except ValueError:
            self.send_error(411)
            return
        if self.headers.get("Transfer-Encoding") or not 0 <= length <= MAX_BODY:
            self.send_error(400)
            return
        try:
            body = json.loads(self.rfile.read(length))
        except json.JSONDecodeError:
            self.send_error(400)
            return
        if not isinstance(body, dict):
            self.send_error(400)
            return
        if self.path == "/_fixture/release":
            with self.lock:
                self.release.set()
            self.send_json({})
            return
        if self.path == "/_fixture/script":
            with self.lock:
                self.release.set()
                type(self).release = Event()
                type(self).settings = body
                type(self).counts = {"route": 0, "activity": 0, "delivered": 0}
            self.send_json({})
            return
        if not isinstance(body.get("messages"), list):
            self.send_error(400)
            return
        if "keep_alive" in body:
            # Synthetic residency probes must not consume a scripted routing call.
            self.send_json(
                {
                    "model": body.get("model", ""),
                    "response": "C",
                    "logprobs": [{"top_logprobs": list(TOP_LOGPROBS)}],
                }
            )
            return
        # The activity question has eight options; tier classification has five.
        messages = body["messages"]
        content = (
            messages[-1].get("content", "")
            if messages and isinstance(messages[-1], dict)
            else ""
        )
        options = (
            content.rpartition("\n\nOptions:")[2] if isinstance(content, str) else ""
        )
        activity = "\nH. " in options
        question = "activity" if activity else "route"
        with self.lock:
            settings, counts, release = self.settings, self.counts, self.release
            counts[question] += 1
        if settings.get("gate"):
            release.wait(8)
        else:
            time.sleep(settings.get("delay_ms", DELAY_SECONDS * 1000) / 1000)
        letter = settings.get(question)
        weights = TOP_LOGPROBS
        if letter:
            weights = [
                {"token": option, "logprob": -0.01 if option == letter else -8.0}
                for option in ("ABCDEFGH" if activity else "ABCDE")
            ]
        try:
            self.send_json(
                {
                    "model": body.get("model", ""),
                    "response": letter or "C",
                    "logprobs": [{"top_logprobs": list(weights)}],
                }
            )
        except (BrokenPipeError, ConnectionResetError):
            return  # The classifier transport timeout may have closed the socket.
        else:
            with self.lock:
                counts["delivered"] += 1

    def send_json(self, value):
        payload = json.dumps(value).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


if __name__ == "__main__":
    print(f"classifier stub: delay {DELAY_SECONDS * 1000:.0f} ms", flush=True)
    ThreadingHTTPServer(("127.0.0.1", 11434), Classifier).serve_forever()
