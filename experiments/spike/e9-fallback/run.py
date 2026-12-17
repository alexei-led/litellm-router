"""Exercise the stock LiteLLM ASGI app; only the provider runs over a real socket."""

import asyncio
import json
import os
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import PackageNotFoundError, version
from pathlib import Path
from threading import Thread
from typing import ClassVar

import httpx


class MockMessages(BaseHTTPRequestHandler):
    plan: ClassVar[dict[str, int]] = {}
    hits: ClassVar[list[dict]] = []

    def do_POST(self) -> None:
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        model = body.get("model")
        status = self.plan.get(model, 400)
        self.hits.append(
            {
                "path": self.path,
                "body": body,
                "headers": [
                    (
                        name.lower(),
                        "<redacted>"
                        if name.lower() in {"authorization", "x-api-key", "cookie"}
                        else value,
                    )
                    for name, value in self.headers.items()
                ],
                "mock_status": status,
            }
        )
        if status == 200:
            response = {
                "id": "msg_e9",
                "type": "message",
                "role": "assistant",
                "model": model,
                "content": [{"type": "text", "text": f"served {model}"}],
                "stop_reason": "end_turn",
                "stop_sequence": None,
                "usage": {"input_tokens": 10, "output_tokens": 4},
            }
        else:
            response = {
                "type": "error",
                "error": {
                    "type": "overloaded_error" if status == 529 else "api_error",
                    "message": f"mock {model} returned {status}",
                },
            }
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(response).encode())

    def log_message(self, format, *args) -> None:
        pass  # The structured trace already records each synthetic hop.


def loopback_only(event: str, args: tuple) -> None:
    if event == "socket.connect":
        _, address = args
        if isinstance(address, tuple) and address[0] not in ("127.0.0.1", "::1"):
            raise RuntimeError("E9 blocks non-loopback connections")
    if event == "socket.getaddrinfo" and args[0] not in ("127.0.0.1", "::1", None):
        raise RuntimeError("E9 blocks external DNS lookups")


async def exercise(config_path: Path, base_url: str) -> bool:
    from hooks import ALIAS, FALLBACK, OUTPUT_CONFIG, PRIMARY, THINKING, Adapter
    from litellm.proxy import proxy_server

    models = {
        ALIAS: "claude-opus-5-5",
        PRIMARY: "claude-opus-4-6",
        FALLBACK: "claude-sonnet-4-6",
    }
    config = {
        "model_list": [
            {
                "model_name": group,
                "litellm_params": {
                    "model": f"anthropic/{model}",
                    "api_base": base_url,
                    "api_key": "e9-unused-provider-placeholder",
                    "input_cost_per_token": cost,
                    "output_cost_per_token": cost,
                },
                "model_info": {"id": f"e9-{group.replace('/', '-')}"},
            }
            for (group, model), cost in zip(
                models.items(), (0.000001, 0.000002, 0.000003), strict=True
            )
        ],
        "general_settings": {
            "master_key": "e9-unused-master-placeholder",
            "custom_auth": "hooks.fixture_auth",
        },
        "litellm_settings": {"callbacks": ["hooks.adapter"], "telemetry": False},
        "router_settings": {
            "num_retries": 0,
            "disable_cooldowns": True,
            "max_fallbacks": 1,
        },
    }
    config_path.write_text(json.dumps(config), encoding="utf-8")
    os.environ["CONFIG_FILE_PATH"] = str(config_path)
    app = proxy_server.app
    passed = True
    async with (
        app.router.lifespan_context(app),
        httpx.AsyncClient(
            transport=httpx.ASGITransport(app=app, raise_app_exceptions=False),
            base_url="http://127.0.0.1",
        ) as client,
    ):
        import litellm

        callback_order = [type(callback).__name__ for callback in litellm.callbacks]
        (adapter,) = (
            callback for callback in litellm.callbacks if isinstance(callback, Adapter)
        )
        assert proxy_server.premium_user is False
        try:
            enterprise = version("litellm-enterprise")
        except PackageNotFoundError:
            enterprise = None
        print(
            json.dumps(
                {
                    "litellm": version("litellm"),
                    "enterprise_installed": enterprise,
                    "premium": proxy_server.premium_user,
                    "callback_order": callback_order,
                }
            )
        )
        for (
            case,
            team,
            primary_status,
            fallback_status,
            expected_status,
            groups,
            failed_groups,
        ) in (
            ("T1 control", "e9-t1", 200, 200, 200, [ALIAS], []),
            ("B529-C200", "e9-t2", 529, 200, 200, [PRIMARY, FALLBACK], [PRIMARY]),
            (
                "B529-C500",
                "e9-t2",
                529,
                500,
                500,
                [PRIMARY, FALLBACK],
                [PRIMARY, FALLBACK],
            ),
        ):
            MockMessages.hits.clear()
            adapter.events.clear()
            MockMessages.plan = {
                models[ALIAS]: 200,
                models[PRIMARY]: primary_status,
                models[FALLBACK]: fallback_status,
            }
            response = await client.post(
                "/v1/messages",
                headers={"x-api-key": team, "anthropic-version": "2023-06-01"},
                json={
                    "model": ALIAS,
                    "max_tokens": 32,
                    "stream": False,
                    "messages": [{"role": "user", "content": case}],
                },
            )
            hits = MockMessages.hits
            pre = [event for event in adapter.events if event["hook"] == "pre"]
            failures = [
                event
                for event in adapter.events
                if event["hook"] == "deployment_failure"
            ]
            checks = {
                "client_status": response.status_code == expected_status,
                "served_content": expected_status != 200
                or response.json()["content"][0]["text"]
                == f"served {models[groups[-1]]}",
                "hops": [
                    (hit["path"], hit["body"].get("model"), hit["mock_status"])
                    for hit in hits
                ]
                == [
                    ("/v1/messages", models[group], MockMessages.plan[models[group]])
                    for group in groups
                ],
                "effort": team == "e9-t1"
                or (
                    bool(hits)
                    and all(
                        hit["body"].get("thinking") == THINKING
                        and hit["body"].get("output_config") == OUTPUT_CONFIG
                        for hit in hits
                    )
                ),
                "once": pre
                == [{"hook": "pre", "model": ALIAS, "call_type": "anthropic_messages"}],
                "failure_attribution": [
                    (
                        event["request_data"]
                        .get("litellm_metadata", {})
                        .get("model_group"),
                        event["request_data"].get("model_info", {}).get("id"),
                        event["fallback_depth"],
                        event["status"],
                        event["exception_class"],
                        event["call_type"],
                    )
                    for event in failures
                ]
                == [
                    (
                        group,
                        f"e9-{group}",
                        1 if group == FALLBACK else None,
                        500,
                        "InternalServerError",
                        "anthropic_messages",
                    )
                    for group in failed_groups
                ],
            }
            print(
                json.dumps(
                    {
                        "case": case,
                        "client_status": response.status_code,
                        "client_body": response.text,
                    }
                )
            )
            for event in [*hits, *adapter.events]:
                print(json.dumps({"case": case, **event}, sort_keys=True))
            print(json.dumps({"case": case, "checks": checks}))
            passed &= all(checks.values())
    return passed


def main() -> int:
    if len(sys.argv) != 2 or Path(sys.argv[1]).suffix != ".yaml":
        raise SystemExit("usage: run.py SCRATCH_CONFIG.yaml")
    config_path = Path(sys.argv[1]).resolve()
    if config_path.exists():
        raise SystemExit("use a new scratch config path")
    os.environ["LITELLM_OFFLINE_MODE"] = "true"
    sys.addaudithook(loopback_only)
    with ThreadingHTTPServer(("127.0.0.1", 0), MockMessages) as server:
        thread = Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            return (
                0
                if asyncio.run(
                    exercise(config_path, f"http://127.0.0.1:{server.server_port}")
                )
                else 1
            )
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    raise SystemExit(main())
