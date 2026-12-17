"""Run only under loopback.sb; keep raw terminal output in memory."""

import errno
import json
import os
import pty
import re
import select
import shutil
import socket
import subprocess
import sys
import termios
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import version
from pathlib import Path
from threading import Thread
from typing import ClassVar
from urllib.parse import urlsplit

import uvicorn
from starlette.requests import Request

KEY = "e6-dummy-proxy-key"
UPSTREAM_KEY = "e6-dummy-upstream-key"
ECHO = "E6 mock response"
CAPTURE_FIELDS = (
    "model",
    "stream",
    "thinking",
    "output_config",
    "effort",
    "max_tokens",
)


def capture(path, headers, body):
    return {
        "path": path,
        "body_keys": sorted(body),
        "body": {key: body[key] for key in CAPTURE_FIELDS if key in body},
        "message_output_configs": [
            item["output_config"]
            for item in body.get("messages", [])
            if "output_config" in item
        ],
        "headers": {
            key: headers[key]
            for key in ("anthropic-version", "anthropic-beta", "user-agent")
            if key in headers
        },
        "scope_headers_present": [
            key
            for key in ("x-claude-code-session-id", "x-claude-code-agent-id")
            if key in headers
        ],
    }


class Mock(BaseHTTPRequestHandler):
    hits: ClassVar[list[dict]] = []

    def do_POST(self):
        path = urlsplit(self.path).path
        if path != "/v1/messages" or self.headers.get("x-api-key") != UPSTREAM_KEY:
            self.send_error(400)
            return
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.hits.append(capture(self.path, self.headers, body))
        message = {
            "id": "msg_e6",
            "type": "message",
            "role": "assistant",
            "model": body["model"],
            "content": [{"type": "text", "text": ECHO}],
            "stop_reason": "end_turn",
            "stop_sequence": None,
            "usage": {"input_tokens": 10, "output_tokens": 4},
        }
        self.send_response(200)
        self.send_header(
            "Content-Type",
            "text/event-stream" if body.get("stream") else "application/json",
        )
        self.end_headers()
        if not body.get("stream"):
            self.wfile.write(json.dumps(message).encode())
            return
        events = [
            {
                "type": "message_start",
                "message": {**message, "content": [], "stop_reason": None},
            },
            {
                "type": "content_block_start",
                "index": 0,
                "content_block": {"type": "text", "text": ""},
            },
            {
                "type": "content_block_delta",
                "index": 0,
                "delta": {"type": "text_delta", "text": ECHO},
            },
            {"type": "content_block_stop", "index": 0},
            {
                "type": "message_delta",
                "delta": {"stop_reason": "end_turn", "stop_sequence": None},
                "usage": {"output_tokens": 4},
            },
            {"type": "message_stop"},
        ]
        for event in events:
            self.wfile.write(
                f"event: {event['type']}\ndata: {json.dumps(event)}\n\n".encode()
            )

    def log_message(self, format, *args):
        pass


def prove_no_egress():
    # Require a policy error, not just a timeout or an unreachable network.
    for family, ip in ((socket.AF_INET, "192.0.2.1"), (socket.AF_INET6, "2001:db8::1")):
        with socket.socket(family) as probe:
            probe.settimeout(1)
            result = probe.connect_ex((ip, 443))
            if result not in {errno.EPERM, errno.EACCES}:
                raise RuntimeError(
                    f"Non-loopback connect not denied by policy: {ip} errno={result}"
                )
            print(f"socket policy: {ip}:443 -> {errno.errorcode[result]}", flush=True)


def serve(root, upstream_port, listener, ingress):
    config = {
        "model_list": [
            {
                "model_name": name,
                "litellm_params": {
                    "model": f"anthropic/{model}",
                    "api_base": f"http://127.0.0.1:{upstream_port}",
                    "api_key": UPSTREAM_KEY,
                    "input_cost_per_token": 0.000001,
                    "output_cost_per_token": 0.000001,
                },
            }
            for name, model in (
                ("router/auto", "claude-sonnet-4-6"),
                ("route-b", "claude-opus-4-6"),
            )
        ],
        "general_settings": {"master_key": KEY},
        "litellm_settings": {"callbacks": ["hooks.adapter"], "telemetry": False},
        "router_settings": {"num_retries": 0, "disable_cooldowns": True},
    }
    path = root / "proxy.yaml"
    path.write_text(json.dumps(config))
    os.environ["CONFIG_FILE_PATH"] = str(path)
    from litellm.proxy.proxy_server import app

    @app.middleware("http")
    async def record(request: Request, call_next):
        if request.method != "POST" or request.url.path != "/v1/messages":
            return await call_next(request)
        if (
            request.headers.get("x-api-key") != KEY
            or "authorization" in request.headers
        ):
            raise RuntimeError("Expected only the dummy client key")
        path = request.url.path
        if request.url.query:
            path += f"?{request.url.query}"
        entry = capture(path, request.headers, await request.json())
        response = await call_next(request)
        ingress.append({**entry, "status": response.status_code})
        return response

    server = uvicorn.Server(uvicorn.Config(app, access_log=False))
    thread = Thread(target=server.run, kwargs={"sockets": [listener]}, daemon=True)
    thread.start()
    return server, thread


def drive(claude, root, base):
    from hooks import FIRST, SECOND

    config = root / "claude"
    config.mkdir()
    # Skip the first-run theme tour without copying any existing settings.
    (config / ".claude.json").write_text(
        json.dumps(
            {
                "hasCompletedOnboarding": True,
                "theme": "dark",
                "projects": {str(root): {"hasTrustDialogAccepted": True}},
            }
        )
    )
    env = {
        "PATH": "/usr/bin:/bin",
        "HOME": str(root),
        "TMPDIR": str(root),
        "TERM": "xterm-256color",
        "ANTHROPIC_API_KEY": KEY,
        "ANTHROPIC_BASE_URL": base,
        "ANTHROPIC_CUSTOM_MODEL_OPTION": "router/auto",
        "ANTHROPIC_CUSTOM_MODEL_OPTION_NAME": "E6 Router Auto",
        "CLAUDE_CONFIG_DIR": str(config),
        "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
    }
    master, slave = pty.openpty()
    termios.tcsetwinsize(slave, (45, 120))
    child = subprocess.Popen(
        [
            claude,
            "--bare",
            "--setting-sources",
            "user",
            "--strict-mcp-config",
            "--tools",
            "",
            "--model",
            "sonnet",
        ],
        cwd=root,
        env=env,
        stdin=slave,
        stdout=slave,
        stderr=slave,
    )
    os.close(slave)
    output = bytearray()

    def wait_for(marker, start=0):
        deadline = time.monotonic() + 15
        needle = marker.replace(b" ", b"")
        while needle not in re.sub(
            rb"\x1b\[[0-?]*[ -/]*[@-~]|\s+", b"", output[start:]
        ):
            if time.monotonic() > deadline or child.poll() is not None:
                raise RuntimeError(f"Claude Code did not render {marker!r}")
            if select.select([master], [], [], 0.2)[0]:
                output.extend(os.read(master, 64 * 1024))

    def send(text):
        os.write(master, text)

    try:
        wait_for(b"Detected a custom API key")
        send(b"\x1b[A")
        time.sleep(0.25)
        send(b"\r")
        wait_for(b"Billing")
        send(b"/model")
        time.sleep(0.25)
        send(b"\r")
        wait_for(b"E6 Router Auto")
        print("picker: E6 Router Auto visible", flush=True)
        start = len(output)
        # In 2.1.334 the current Sonnet row is two rows above the custom row.
        for key in (b"\x1b[B", b"\x1b[B", b"\r"):
            send(key)
            time.sleep(0.25)
        wait_for(b"Set model to", start)
        print("picker: selection confirmed", flush=True)
        for prompt in (FIRST, SECOND):
            start = len(output)
            send(prompt.encode())
            time.sleep(0.25)
            send(b"\r")
            wait_for(ECHO.encode(), start)
    finally:
        child.kill()
        child.wait(timeout=5)
        os.close(master)


def main():
    prove_no_egress()
    assert version("litellm") == "1.109.0"
    claude = shutil.which("claude")
    assert claude
    root = Path(sys.argv[1]).resolve()
    root.mkdir(mode=0o700)
    clean_env = {
        "PATH": "/usr/bin:/bin",
        "HOME": str(root),
        "TMPDIR": str(root),
        "LITELLM_OFFLINE_MODE": "true",
    }
    os.environ.clear()
    os.environ.update(clean_env)
    print(subprocess.check_output([claude, "--version"], text=True).strip())
    print(f"LiteLLM {version('litellm')}")
    ingress = []
    with (
        ThreadingHTTPServer(("127.0.0.1", 0), Mock) as upstream,
        socket.socket() as listener,
    ):
        Thread(target=upstream.serve_forever, daemon=True).start()
        listener.bind(("127.0.0.1", 0))
        server, thread = serve(root, upstream.server_port, listener, ingress)
        try:
            drive(claude, root, f"http://127.0.0.1:{listener.getsockname()[1]}")
        finally:
            server.should_exit = True
            thread.join(timeout=5)
            upstream.shutdown()
            for name, hits in (("ingress", ingress), ("upstream", Mock.hits)):
                (root / f"{name}.json").write_text(json.dumps(hits, indent=2) + "\n")
        assert [hit["status"] for hit in ingress] == [200, 200], ingress
        assert [hit["body"]["model"] for hit in ingress] == [
            "router/auto",
            "router/auto",
        ], ingress
        assert [hit["body"]["model"] for hit in Mock.hits] == [
            "claude-sonnet-4-6",
            "claude-opus-4-6",
        ], Mock.hits
        for index, effort in enumerate(("high", "low")):
            received, sent = ingress[index], Mock.hits[index]
            assert received["body"]["output_config"]["effort"] == "high"
            assert sent["body"]["output_config"]["effort"] == effort
            assert (
                received["body"]["thinking"]
                == sent["body"]["thinking"]
                == {"type": "adaptive", "display": "updates"}
            )
            assert set(received["headers"]["anthropic-beta"].split(",")) == set(
                sent["headers"]["anthropic-beta"].split(",")
            )
        print(
            "PASS: baseline high -> high; rewrite high -> low on route-b; thinking and beta set preserved"
        )


if __name__ == "__main__":
    main()
