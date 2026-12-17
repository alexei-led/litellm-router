"""Capture the body sent by the stock LiteLLM proxy to a loopback mock."""

import asyncio
import json
import os
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import PackageNotFoundError, version
from pathlib import Path
from threading import Thread
from typing import ClassVar

PIN = "1.109.0"
MODEL = "claude-opus-4-8"
STALE_THINKING = {"type": "enabled", "budget_tokens": 2048}
STALE_EFFORT = "low"


class MockMessages(BaseHTTPRequestHandler):
    hits: ClassVar[list[tuple[str, bytes]]] = []

    def do_POST(self) -> None:
        raw = self.rfile.read(int(self.headers["Content-Length"]))
        self.hits.append((self.path, raw))
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(
            json.dumps(
                {
                    "id": "msg_e5",
                    "type": "message",
                    "role": "assistant",
                    "model": MODEL,
                    "content": [{"type": "text", "text": "mock E5"}],
                    "stop_reason": "end_turn",
                    "stop_sequence": None,
                    "usage": {"input_tokens": 1, "output_tokens": 1},
                }
            ).encode()
        )

    def log_message(self, format: str, *args: object) -> None:
        pass


def loopback_only(event: str, args: tuple) -> None:
    if event == "socket.connect":
        _, address = args
        if isinstance(address, tuple) and address[0] not in ("127.0.0.1", "::1"):
            raise RuntimeError("E5 blocks non-loopback IP connections")
    if event == "socket.getaddrinfo" and args[0] not in ("127.0.0.1", "::1", None):
        raise RuntimeError("E5 blocks external DNS lookups")


async def exercise(run_dir: Path, base_url: str) -> bool:
    import httpx
    import litellm
    from hooks import ALIAS, LEVELS, TARGET
    from litellm.proxy import proxy_server

    config = {
        "model_list": [
            {
                "model_name": group,
                "litellm_params": {
                    "model": f"anthropic/{model}",
                    "api_base": base_url,
                    "api_key": "mock-provider-placeholder",
                    "drop_params": True,
                },
            }
            for group, model in ((ALIAS, "claude-opus-4-6"), (TARGET, MODEL))
        ],
        "general_settings": {"master_key": "mock-proxy-placeholder"},
        "litellm_settings": {
            "callbacks": ["hooks.adapter"],
            "telemetry": False,
            "drop_params": True,
        },
        "router_settings": {"num_retries": 0, "disable_cooldowns": True},
    }
    config_path = run_dir / "config.yaml"
    config_path.write_text(json.dumps(config), encoding="utf-8")
    os.environ["CONFIG_FILE_PATH"] = str(config_path)
    app = proxy_server.app
    passed = True
    async with (
        app.router.lifespan_context(app),
        httpx.AsyncClient(
            transport=httpx.ASGITransport(app=app), base_url="http://127.0.0.1"
        ) as client,
    ):
        assert litellm.drop_params is True
        assert proxy_server.premium_user is False
        try:
            enterprise = version("litellm-enterprise")
        except PackageNotFoundError:
            enterprise = None
        print(
            f"LiteLLM {PIN}; Python {sys.version.split()[0]}; drop_params=true; "
            f"premium=false; litellm-enterprise={enterprise}"
        )
        for level in LEVELS:
            MockMessages.hits.clear()
            response = await client.post(
                "/v1/messages",
                headers={
                    "x-api-key": "mock-proxy-placeholder",
                    "anthropic-version": "2023-06-01",
                },
                json={
                    "model": ALIAS,
                    "max_tokens": 4096,
                    "messages": [{"role": "user", "content": level}],
                    "thinking": STALE_THINKING,
                    "output_config": {
                        "effort": "max" if level == STALE_EFFORT else STALE_EFFORT
                    },
                },
            )
            checks = {
                "http_200": response.status_code == 200,
                "one_hit": len(MockMessages.hits) == 1,
            }
            for index, (path, raw) in enumerate(MockMessages.hits):
                filename = f"anthropic-{level}" + (f"-{index + 1}" if index else "")
                (run_dir / f"{filename}.json").write_bytes(raw)
                body = json.loads(raw)
                checks[f"hit_{index + 1}_route"] = (
                    path == "/v1/messages" and body.get("model") == MODEL
                )
                checks[f"hit_{index + 1}_thinking"] = body.get("thinking") == {
                    "type": "disabled" if level == "none" else "adaptive"
                }
                checks[f"hit_{index + 1}_effort"] = (
                    "effort" not in body.get("output_config", {})
                    if level == "none"
                    else body.get("output_config") == {"effort": level}
                )
            ok = all(checks.values())
            passed &= ok
            print(
                f"{level}: {'PASS' if ok else 'FAIL'} HTTP {response.status_code}; {checks}"
            )
    return passed


def main() -> int:
    if len(sys.argv) != 2:
        raise SystemExit("usage: run.py NEW_OUTPUT_DIRECTORY")
    if version("litellm") != PIN:
        raise SystemExit(f"E5 requires LiteLLM {PIN}")
    run_dir = Path(sys.argv[1]).resolve()
    run_dir.mkdir()
    os.environ["LITELLM_OFFLINE_MODE"] = "true"
    sys.addaudithook(loopback_only)
    with ThreadingHTTPServer(("127.0.0.1", 0), MockMessages) as server:
        thread = Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            return (
                0
                if asyncio.run(
                    exercise(run_dir, f"http://127.0.0.1:{server.server_port}")
                )
                else 1
            )
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    raise SystemExit(main())
