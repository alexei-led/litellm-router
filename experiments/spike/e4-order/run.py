"""Exercise the stock proxy ASGI app against an HTTP mock on loopback."""

import argparse
import json
import os
import secrets
import shutil
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import version
from pathlib import Path
from tempfile import TemporaryDirectory
from threading import Thread


def loopback_only(event, args):
    if event == "socket.connect" and isinstance(args[1], tuple):
        host = args[1][0]
    elif event == "socket.getaddrinfo":
        host = args[0]
    else:
        return
    if host not in {"127.0.0.1", "::1"}:
        raise PermissionError("E4 permits only loopback TCP")


def run(order: str, scratchpad: Path) -> None:
    # Do not inherit provider credentials, proxy settings, or local LiteLLM config.
    os.environ.clear()
    mock_key = f"sk-{secrets.token_hex(32)}"
    os.environ.update(
        LITELLM_MASTER_KEY=mock_key,
        LITELLM_LOCAL_MODEL_COST_MAP="True",
        HF_HUB_OFFLINE="1",
        DO_NOT_TRACK="1",
    )
    sys.addaudithook(loopback_only)

    from e4_hooks import ALLOWED, BETA_HEADER, DENIED, TARGET
    from fastapi.testclient import TestClient

    build = version("litellm")
    assert build == "1.109.0", build
    print(f"E4 order={order} litellm={build}", flush=True)
    callbacks = ["e4_hooks.adapter", "e4_hooks.gateway_hook_stub"]
    if order == "B":
        callbacks.reverse()
    hits: list[tuple[str, str, str | None]] = []

    class MockProvider(BaseHTTPRequestHandler):
        def log_message(self, format: str, *args: object) -> None:
            pass

        def do_POST(self):
            model = json.loads(self.rfile.read(int(self.headers["Content-Length"])))[
                "model"
            ]
            beta = self.headers.get(BETA_HEADER)
            hits.append((self.path, model, beta))
            print(f"E4 mock {self.path} model={model} beta={beta}", flush=True)
            if self.path.endswith("/count_tokens"):
                payload = {"input_tokens": 1}
            else:
                payload = {
                    "id": "msg_e4",
                    "model": model,
                    "type": "message",
                    "role": "assistant",
                    "content": [{"type": "text", "text": "mock"}],
                    "stop_reason": "end_turn",
                    "stop_sequence": None,
                    "usage": {"input_tokens": 1, "output_tokens": 1},
                }
            body = json.dumps(payload).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    with (
        ThreadingHTTPServer(("127.0.0.1", 0), MockProvider) as upstream,
        TemporaryDirectory(dir=scratchpad) as tmp,
    ):
        folder = Path(tmp)
        port = upstream.server_port
        config_path = folder / "e4.yaml"
        shutil.copyfile(Path(__file__).with_name("e4_hooks.py"), folder / "e4_hooks.py")
        config_path.write_text(
            json.dumps(
                {
                    "model_list": [
                        {
                            "model_name": group,
                            "litellm_params": {
                                "model": model,
                                "api_base": f"http://127.0.0.1:{port}/{leg}",
                                "api_key": "not-a-provider-key",
                                "input_cost_per_token": price,
                                **(
                                    {"guardrails": ["target-guardrail"]}
                                    if group == TARGET
                                    else {}
                                ),
                            },
                        }
                        for group, model, leg, price in [
                            (
                                "router/auto",
                                "anthropic/claude-haiku-4-5",
                                "a",
                                0.000001,
                            ),
                            (TARGET, "anthropic/claude-sonnet-4-6", "b", 0.000003),
                        ]
                    ],
                    "router_settings": {"num_retries": 0},
                    "litellm_settings": {
                        "callbacks": callbacks,
                        "disable_hf_tokenizer_download": True,
                    },
                    "guardrails": [
                        {
                            "guardrail_name": name,
                            "litellm_params": {
                                "guardrail": "e4_hooks.TraceGuardrail",
                                "mode": "pre_call",
                                "default_on": default_on,
                                "scan_raw_request": raw,
                            },
                        }
                        for name, default_on, raw in [
                            ("default-guardrail", True, False),
                            ("target-guardrail", False, False),
                            ("raw-guardrail", True, True),
                        ]
                    ],
                }
            )
        )
        os.environ["CONFIG_FILE_PATH"] = str(config_path)
        from litellm.proxy.proxy_server import app

        worker = Thread(target=upstream.serve_forever, daemon=True)
        worker.start()
        try:
            with TestClient(app) as proxy:
                proxy.headers["Authorization"] = f"Bearer {mock_key}"
                request = {
                    "model": "router/auto",
                    "messages": [{"role": "user", "content": "test"}],
                }
                response = proxy.post(
                    "/v1/messages",
                    json={**request, "max_tokens": 16},
                    headers={
                        BETA_HEADER: f"{ALLOWED},{DENIED}",
                        "x-litellm-call-id": "e4-client-id",
                    },
                )
                print(
                    f"E4 client messages HTTP {response.status_code} call_id={response.headers.get('x-litellm-call-id')}"
                )
                response.raise_for_status()
                assert len(hits) == 1, hits
                path, model, beta = hits[0]
                assert (path, model) == ("/b/v1/messages", "claude-sonnet-4-6"), hits
                expected = {ALLOWED} if order == "A" else {ALLOWED, DENIED}
                assert set((beta or "").split(",")) == expected, hits

                print("E4 client starting count_tokens", flush=True)
                response = proxy.post("/v1/messages/count_tokens", json=request)
                print(f"E4 client count_tokens HTTP {response.status_code}")
                response.raise_for_status()
                assert response.json()["input_tokens"] == 1
                assert [hit[:2] for hit in hits[1:]] == [
                    ("/a/v1/messages/count_tokens", "claude-haiku-4-5")
                ], hits
        finally:
            upstream.shutdown()
            worker.join()
    print(f"E4 PASS order={order}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("order", choices=["A", "B"])
    parser.add_argument("scratchpad", type=Path)
    args = parser.parse_args()
    run(args.order, args.scratchpad)
