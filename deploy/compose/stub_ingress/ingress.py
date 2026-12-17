"""Loopback fixture ingress. Accept only synthetic model inference traffic."""

import errno
import http.client
import json
import os
import sys
from collections import Counter
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from itertools import cycle
from select import select
from socket import MSG_PEEK, SHUT_RDWR
from threading import Event, Lock, Thread
from time import monotonic
from urllib.parse import urlsplit

PROXIES = os.environ["PROXY_HOSTS"].split(",")
DESTINATIONS = cycle(PROXIES)
FORWARD = (
    "anthropic-version",
    "anthropic-beta",
    "x-litellm-priority",
    "x-claude-code-session-id",
    "x-claude-code-agent-id",
)
RESPONSE = (
    "content-type",
    "x-router-decision",
    "x-litellm-request-prioritization-used",
)


DIAGNOSE = os.getenv("R1_DIAGNOSE") == "1"


class UpstreamPool:
    # Bound idle sockets without adding another admission queue under load.
    idle_limit = 64
    idle_timeout = 2.0

    def __init__(self, host):
        self.host = host
        self.lock = Lock()
        self.idle = []
        self.counts = Counter()

    def record(self, key):
        if DIAGNOSE:
            with self.lock:
                self.counts[key] += 1

    def acquire(self):
        while True:
            with self.lock:
                entry = self.idle.pop() if self.idle else None
            if entry is None:
                self.record("new")
                return http.client.HTTPConnection(self.host, 4000, timeout=15)
            expires, conn = entry
            try:
                # A read-ready idle socket can have a FIN or unsolicited bytes.
                # Discard it before sending any part of a POST.
                if (
                    monotonic() < expires
                    and conn.sock is not None
                    and not select([conn.sock], [], [], 0)[0]
                ):
                    self.record("reused")
                    return conn
            except (OSError, ValueError):
                pass
            conn.close()
            self.record("stale_idle")

    def release(self, conn):
        with self.lock:
            if len(self.idle) < self.idle_limit:
                self.idle.append((monotonic() + self.idle_timeout, conn))
                return
        conn.close()
        self.record("idle_limit")

    def snapshot(self):
        with self.lock:
            return dict(self.counts) | {"idle": len(self.idle)}


POOLS = (
    {host: UpstreamPool(host) for host in PROXIES}
    if os.getenv("R1_REUSE_UPSTREAM") == "1"
    else {}
)


def transport_fault(error):
    if isinstance(error, http.client.RemoteDisconnected):
        return "remote_disconnect"
    if isinstance(error, ConnectionRefusedError):
        return "connection_refused"
    if isinstance(error, ConnectionResetError):
        return "connection_reset"
    if isinstance(error, BrokenPipeError):
        return "broken_pipe"
    if isinstance(error, TimeoutError):
        return "timeout"
    if isinstance(error, http.client.HTTPException):
        return "http_protocol"
    if isinstance(error, OSError) and error.errno is not None:
        return errno.errorcode.get(error.errno, "os_error")
    return "os_error"


class Ingress(BaseHTTPRequestHandler):
    def log_message(self, format, *args):
        pass

    def trace_error(self, stage, fault, status=None, proxy=None):
        if not DIAGNOSE:
            return
        slot = getattr(self, "headers", {}).get("x-r1-slot", "")
        if not slot.isascii() or not slot.isdecimal() or len(slot) > 8:
            return
        record = {"slot": int(slot), "stage": stage, "fault": fault}
        if status is not None:
            record["status"] = status
        if proxy in ("litellm-1", "litellm-2"):
            record["proxy"] = proxy
        sys.stdout.write(
            "r1-ingress " + json.dumps(record, separators=(",", ":")) + "\n"
        )
        sys.stdout.flush()

    def send_error(self, code, message=None, explain=None):
        if DIAGNOSE:
            self.trace_error("ingress_response", "local_response", code)
        super().send_error(code, message, explain)

    def end_headers(self):
        if DIAGNOSE:
            self.send_header("x-r1-emitter", getattr(self, "emitter", "ingress"))
        super().end_headers()

    def do_GET(self):
        if (
            DIAGNOSE
            and self.client_address[0] == "127.0.0.1"
            and self.path == "/_fixture/r1-stats"
        ):
            body = json.dumps(
                {
                    "upstream_pool": {
                        name: pool.snapshot() for name, pool in POOLS.items()
                    }
                }
            ).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if self.path != "/healthz":
            self.send_error(404)
            return
        self.send_response(204)
        self.end_headers()

    def do_POST(self):
        if not self.path.startswith("/") or urlsplit(self.path).path not in {
            "/v1/messages",
            "/v1/messages/count_tokens",
            "/v1/chat/completions",
            "/v1/responses",
        }:
            self.send_error(404)
            return
        try:
            length = int(self.headers.get("Content-Length", ""))
        except ValueError:
            self.send_error(411)
            return
        if self.headers.get("Transfer-Encoding") or not 0 <= length <= 8 * 1024 * 1024:
            self.send_error(400)
            return
        # Allowlist instead of copying incoming auth or identity headers.
        headers = {name: self.headers[name] for name in FORWARD if name in self.headers}
        if DIAGNOSE and os.getenv("R1_TAIL") == "1":
            slot = self.headers.get("x-r1-slot", "")
            if slot.isascii() and slot.isdecimal() and len(slot) <= 8:
                headers["x-r1-slot"] = slot
        headers.update(
            {
                "content-type": "application/json",
                "x-gateway-user": "stub-user",
                "x-gateway-group": "team-t2",
            }
        )
        master_key = os.environ["LITELLM_MASTER_KEY"]
        if os.getenv("ROUTER_CONFORMANCE") in {"control", "routed"}:
            headers["x-litellm-api-key"] = master_key
            for name in ("authorization", "x-api-key"):
                if name in self.headers:
                    headers[name] = self.headers[name]
        else:
            headers["authorization"] = f"Bearer {master_key}"
        # Only conformance clients can pick the default-off or opt-in fixture.
        selected = self.headers.get("x-fixture-proxy")
        proxy = (
            selected
            if os.getenv("ROUTER_CONFORMANCE") == "routed" and selected in PROXIES
            else next(DESTINATIONS)
        )
        pool = POOLS.get(proxy)
        upstream = (
            pool.acquire()
            if pool is not None
            else http.client.HTTPConnection(proxy, 4000, timeout=15)
        )
        reusable = False
        try:
            stage = "client_body"
            try:
                body = self.rfile.read(length)
                stage = "proxy_connect_or_send"
                upstream.request("POST", self.path, body, headers)
                upstream_socket = upstream.sock
                stage = "proxy_headers"
                reply = upstream.getresponse()
            except (OSError, http.client.HTTPException) as error:
                if DIAGNOSE:
                    self.trace_error(stage, transport_fault(error), 502, proxy)
                self.send_error(502)
                return
            if DIAGNOSE:
                self.emitter = "litellm"
                if reply.status != 200:
                    self.trace_error(
                        "proxy_response", "http_status", reply.status, proxy
                    )
            try:
                self.send_response(reply.status)
                if DIAGNOSE or os.getenv("ROUTER_CONFORMANCE") == "routed":
                    self.send_header("x-fixture-proxy", proxy)
                for name in RESPONSE:
                    if (value := reply.getheader(name)) is not None:
                        self.send_header(name, value)
                # Close-delimited: HTTPConnection decodes upstream chunks.
                self.end_headers()
            except OSError as error:
                if DIAGNOSE:
                    self.trace_error(
                        "client_headers", transport_fault(error), proxy=proxy
                    )
                raise
            done = Event()
            watcher = None
            if reply.getheader("content-type", "").startswith("text/event-stream"):
                watcher = Thread(
                    target=self.forward_disconnect, args=(upstream_socket, done)
                )
                watcher.start()
            stage = "proxy_body"
            try:
                while chunk := reply.read1(4096):
                    stage = "client_body_write"
                    self.wfile.write(chunk)
                    stage = "proxy_body"
                if DIAGNOSE and reply.length:
                    self.trace_error(stage, "incomplete_body", proxy=proxy)
                # Never return a streaming, truncated, or undelivered response's socket.
                reusable = (
                    pool is not None
                    and watcher is None
                    and not reply.will_close
                    and not reply.length
                    and reply.isclosed()
                    and upstream.sock is not None
                )
            except (OSError, http.client.HTTPException) as error:
                if DIAGNOSE:
                    self.trace_error(stage, transport_fault(error), proxy=proxy)
            finally:
                done.set()
                if watcher is not None:
                    watcher.join()
        finally:
            if reusable and pool is not None:
                pool.release(upstream)
            else:
                upstream.close()

    def forward_disconnect(self, upstream_socket, done):
        # The request body has already been consumed. A read-ready downstream
        # socket with no bytes left is EOF, even if the upstream is idle.
        while not done.is_set():
            if not select([self.connection], [], [], 0.05)[0]:
                continue
            try:
                if self.connection.recv(1, MSG_PEEK):
                    return  # Do not consume pipelined input.
                if DIAGNOSE:
                    self.trace_error("client_disconnect", "eof")
            except OSError as error:
                if DIAGNOSE:
                    self.trace_error("client_disconnect", transport_fault(error))
            if upstream_socket is not None:
                try:
                    upstream_socket.shutdown(SHUT_RDWR)
                except OSError:
                    pass  # The upstream already closed.
            return


if __name__ == "__main__":
    if DIAGNOSE and (backlog := os.getenv("R1_FIXTURE_BACKLOG")):
        ThreadingHTTPServer.request_queue_size = int(backlog)
    if DIAGNOSE:
        print(f"r1-accept-backlog {ThreadingHTTPServer.request_queue_size}", flush=True)
    ThreadingHTTPServer(("0.0.0.0", 8080), Ingress).serve_forever()
