"""Loopback-only LiteLLM E1 characterization; not a production adapter."""

import argparse
import asyncio
import json
import os
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import version
from math import isclose
from pathlib import Path
from threading import Thread

import httpx
import litellm
from fastapi import HTTPException, Request
from litellm.integrations.custom_guardrail import CustomGuardrail
from litellm.integrations.custom_logger import CustomLogger
from litellm.proxy import proxy_server as proxy
from litellm.proxy._types import UserAPIKeyAuth
from litellm.proxy.auth.auth_checks import can_key_call_resolved_model
from litellm.proxy.policy_engine.policy_resolver import PolicyResolver
from litellm.proxy.spend_tracking.spend_tracking_utils import get_logging_payload
from litellm.proxy.utils import check_and_merge_model_level_guardrails
from litellm.types.proxy.policy_engine import PolicyMatchContext

ALIAS = "router/auto"
TARGET = "route-b"
MODELS = {
    ALIAS: "claude-haiku-4-5-20251001",
    TARGET: "claude-sonnet-4-6",
    "route-c": "claude-opus-4-6",
}
IDS = dict(zip(MODELS, ("mock-a", "mock-b", "mock-c"), strict=True))
FAKE_AUTH = {"fixture-t1": [ALIAS], "fixture-t2": list(MODELS)}
EVENTS: list[dict] = []


def record(event: str, **fields: object) -> None:
    EVENTS.append({"event": event, **fields})
    print(json.dumps(EVENTS[-1]), flush=True)


def loopback_only(event: str, args: tuple) -> None:
    if (
        event == "socket.connect"
        and isinstance(args[1], tuple)
        and args[1][0] != "127.0.0.1"
    ):
        raise RuntimeError("E1 permits loopback connections only")
    if event == "socket.getaddrinfo" and args[0] != "127.0.0.1":
        raise RuntimeError("E1 permits loopback lookups only")


async def auth(request: Request, api_key: str) -> UserAPIKeyAuth:
    if api_key not in FAKE_AUTH:
        raise HTTPException(status_code=401, detail="Unknown fixture caller")
    identity = UserAPIKeyAuth(user_id=api_key, models=FAKE_AUTH[api_key])
    body = await request.json()
    if body["model"] not in identity.models:
        raise HTTPException(status_code=403, detail="Model not allowed by fixture")
    return identity


class Adapter(CustomLogger):
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        record("pre_call", call_type=call_type)
        if call_type != "anthropic_messages" or data.get("model") != ALIAS:
            return data
        record(
            "hook",
            call_type=call_type,
            raw_headers_present="raw_headers" in data.get("secret_fields", {}),
        )
        projection = {"model": data["model"], "max_tokens": data["max_tokens"]}
        record("decision_stub", request=projection, proposed=TARGET)
        if TARGET not in user_api_key_dict.models:
            record("rejected", reason="access")
            return data
        await can_key_call_resolved_model(
            TARGET, proxy.llm_model_list, user_api_key_dict, proxy.llm_router
        )
        if PolicyResolver.resolve_pipelines_for_context(
            PolicyMatchContext(model=TARGET)
        ):
            record("rejected", reason="pipeline")
            return data
        rewritten = check_and_merge_model_level_guardrails(
            {**data, "model": TARGET, "output_config": {"effort": "high"}},
            proxy.llm_router,
            trust_client_model_info=False,
        )
        rewritten["litellm_metadata"]["spend_logs_metadata"] = {
            "requested_model": data["model"],
            "decision_id": "e1-decision",
            "attempt_id": data["litellm_call_id"],
        }
        return rewritten

    async def async_post_call_response_headers_hook(
        self,
        data,
        user_api_key_dict,
        response,
        request_headers=None,
        litellm_call_info=None,
    ):
        metadata = data.get("litellm_metadata", {}).get("spend_logs_metadata", {})
        decision = metadata.get("decision_id")
        if decision:
            record("headers_hook", decision=decision)
            return {"x-router-decision": decision}
        return None

    async def async_log_success_event(self, kwargs, response_obj, start_time, end_time):
        sl = kwargs["standard_logging_object"]
        row = get_logging_payload(
            kwargs, response_obj, start_time, end_time, proxy.llm_router
        )
        metadata = json.loads(row["metadata"])
        record(
            "spend_payload",
            model_group=row["model_group"],
            model_id=row["model_id"],
            spend=row["spend"],
            prompt_tokens=row["prompt_tokens"],
            completion_tokens=row["completion_tokens"],
            spend_logs_metadata=metadata.get("spend_logs_metadata"),
        )
        record(
            "outcome_stub",
            model_group=sl["model_group"],
            model_id=sl["model_id"],
            cost=sl["response_cost"],
        )


adapter = Adapter()


class Marker(CustomGuardrail):
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        record("guardrail", name=self.guardrail_name, model=data["model"])
        return data


class Provider(BaseHTTPRequestHandler):
    def log_message(self, format, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        record(
            "provider",
            path=self.path,
            model=body["model"],
            effort=body.get("output_config"),
            stream=body.get("stream", False),
        )
        if self.path.endswith("/count_tokens"):
            self.respond("application/json", json.dumps({"input_tokens": 10}))
            return
        usage = {"input_tokens": 10, "output_tokens": 3}
        message = {
            "id": "msg_mock",
            "type": "message",
            "role": "assistant",
            "model": body["model"],
            "content": [{"type": "text", "text": "mock reply"}],
            "stop_reason": "end_turn",
            "stop_sequence": None,
            "usage": usage,
        }
        if not body.get("stream"):
            self.respond("application/json", json.dumps(message))
            return
        events = [
            (
                "message_start",
                {
                    "message": {
                        **message,
                        "content": [],
                        "stop_reason": None,
                        "usage": {**usage, "output_tokens": 0},
                    }
                },
            ),
            (
                "content_block_start",
                {"index": 0, "content_block": {"type": "text", "text": ""}},
            ),
            (
                "content_block_delta",
                {"index": 0, "delta": {"type": "text_delta", "text": "mock reply"}},
            ),
            ("content_block_stop", {"index": 0}),
            (
                "message_delta",
                {
                    "delta": {"stop_reason": "end_turn", "stop_sequence": None},
                    "usage": usage,
                },
            ),
            ("message_stop", {}),
        ]
        self.respond(
            "text/event-stream",
            "".join(
                f"event: {kind}\ndata: {json.dumps({'type': kind, **data})}\n\n"
                for kind, data in events
            ),
        )

    def respond(self, content_type: str, payload: str) -> None:
        encoded = payload.encode()
        self.send_response(200)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)


def config(port: int, phase: str) -> dict:
    model_list = []
    for i, (group, provider_model) in enumerate(MODELS.items()):
        params = {
            "model": f"anthropic/{provider_model}",
            "api_base": f"http://127.0.0.1:{port}/{IDS[group]}",
            "api_key": "fixture-not-a-provider-key",
            "input_cost_per_token": (1, 4, 9)[i] * 1e-6,
            "output_cost_per_token": (2, 8, 18)[i] * 1e-6,
        }
        if group == TARGET and phase != "base":
            params["guardrails"] = ["target-flat"]
        model_list.append(
            {
                "model_name": group,
                "model_info": {"id": IDS[group]},
                "litellm_params": params,
            }
        )
    result = {
        "model_list": model_list,
        "router_settings": {"num_retries": 0},
        "general_settings": {"custom_auth": "__main__.auth"},
        "litellm_settings": {"callbacks": ["__main__.adapter"], "drop_params": True},
    }
    if phase != "base":
        names = (
            ["target-flat"] if phase == "flat" else ["target-flat", "target-pipeline"]
        )
        result["guardrails"] = [
            {
                "guardrail_name": name,
                "litellm_params": {"guardrail": "__main__.Marker", "mode": "pre_call"},
            }
            for name in names
        ]
    if phase == "pipeline":
        result["policies"] = {
            "b-policy": {
                "guardrails": {"add": ["target-pipeline"]},
                "pipeline": {
                    "mode": "pre_call",
                    "steps": [
                        {
                            "guardrail": "target-pipeline",
                            "on_fail": "block",
                            "on_pass": "allow",
                        }
                    ],
                },
            }
        }
        result["policy_attachments"] = [{"policy": "b-policy", "models": [TARGET]}]
    return result


async def exercise(
    client: httpx.AsyncClient, phase: str, model: str, stream: bool, caller: str
) -> None:
    start = len(EVENTS)
    record("case", phase=phase, model=model, stream=stream, caller=caller)
    response = await client.post(
        "/v1/messages",
        headers={"x-api-key": caller},
        json={
            "model": model,
            "messages": [{"role": "user", "content": "fixture"}],
            "max_tokens": 64,
            "stream": stream,
        },
    )
    record(
        "response",
        status=response.status_code,
        headers={
            key: val
            for key, val in response.headers.items()
            if key
            in {
                "x-router-decision",
                "x-litellm-model-id",
                "x-litellm-response-cost",
                "x-litellm-applied-guardrails",
            }
        },
        completed=not stream or "event: message_stop" in response.text,
    )
    if response.is_error:
        raise RuntimeError(
            f"Messages failed: {response.status_code}: {response.text[:400]}"
        )
    assert response.status_code == 200
    assert not stream or "event: message_stop" in response.text
    async with asyncio.timeout(5):
        while not any(e["event"] == "outcome_stub" for e in EVENTS[start:]):
            await asyncio.sleep(0.01)
    seen = EVENTS[start:]
    rewrite = model == ALIAS and phase != "pipeline" and caller == "fixture-t2"
    target = TARGET if rewrite or model == TARGET else ALIAS
    cost = 0.000064 if target == TARGET else 0.000016
    (upstream,) = [e for e in seen if e["event"] == "provider"]
    assert upstream == {
        "event": "provider",
        "model": MODELS[target],
        "path": f"/{IDS[target]}/v1/messages",
        "effort": {"effort": "high"} if rewrite else None,
        "stream": stream,
    }, upstream
    (spend,) = [e for e in seen if e["event"] == "spend_payload"]
    (outcome,) = [e for e in seen if e["event"] == "outcome_stub"]
    for event in (spend, outcome):
        assert event["model_group"] == target and event["model_id"] == IDS[target], (
            event
        )
    assert isclose(spend["spend"], cost) and isclose(outcome["cost"], cost), (
        spend,
        outcome,
    )
    assert (spend["prompt_tokens"], spend["completion_tokens"]) == (10, 3), spend
    assert response.headers["x-litellm-model-id"] == IDS[target]
    if rewrite:
        assert spend["spend_logs_metadata"]["requested_model"] == ALIAS, spend
        assert response.headers["x-router-decision"] == "e1-decision"
    else:
        assert (
            spend["spend_logs_metadata"] is None
            and "x-router-decision" not in response.headers
        )
    assert sum(e["event"] == "headers_hook" for e in seen) == int(rewrite)
    guardrails = [e["name"] for e in seen if e["event"] == "guardrail"]
    expected = ["target-flat"] if phase == "flat" and rewrite else []
    if model == TARGET and phase == "pipeline":
        expected = ["target-pipeline", "target-flat"]
    assert guardrails == expected, seen
    assert [e["reason"] for e in seen if e["event"] == "rejected"] == (
        ["access"]
        if caller == "fixture-t1"
        else ["pipeline"]
        if phase == "pipeline" and model == ALIAS
        else []
    )
    record("pass", phase=phase, model=model, stream=stream, caller=caller)


async def run(phase: str, config_path: Path, port: int) -> None:
    config_path.write_text(json.dumps(config(port, phase)), encoding="utf-8")
    os.environ["CONFIG_FILE_PATH"] = str(config_path)
    async with (
        proxy.app.router.lifespan_context(proxy.app),
        httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app),
            base_url="http://127.0.0.1",
        ) as client,
    ):
        order = [type(cb).__name__ for cb in litellm.callbacks]
        record("callbacks", order=order)
        assert "Adapter" in order and (
            "Marker" not in order or order.index("Adapter") < order.index("Marker")
        ), order
        for stream in (False, True):
            await exercise(client, phase, ALIAS, stream, "fixture-t2")
            if phase == "pipeline":
                await exercise(client, phase, TARGET, stream, "fixture-t2")
            if phase == "base":
                await exercise(client, phase, ALIAS, stream, "fixture-t1")
        if phase == "base":
            start = len(EVENTS)
            response = await client.post(
                "/v1/messages/count_tokens",
                headers={"x-api-key": "fixture-t2"},
                json={
                    "model": ALIAS,
                    "messages": [{"role": "user", "content": "fixture"}],
                },
            )
            assert response.status_code == 200, response.text
            assert response.json()["input_tokens"] == 10, response.text
            assert not any(e["event"] == "pre_call" for e in EVENTS[start:])
            assert [e["path"] for e in EVENTS[start:] if e["event"] == "provider"] == [
                "/mock-a/v1/messages/count_tokens"
            ]
            record(
                "count_tokens_pass",
                status=response.status_code,
                input_tokens=10,
                pre_call_hooks=0,
            )


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("phase", choices=("base", "flat", "pipeline"))
    parser.add_argument(
        "config_path", type=Path, help="Fresh .yaml path in a scratch directory"
    )
    args = parser.parse_args()
    assert version("litellm") == "1.109.0"
    assert not args.config_path.exists(), "Use a fresh config path"
    sys.addaudithook(loopback_only)
    with ThreadingHTTPServer(("127.0.0.1", 0), Provider) as server:
        Thread(target=server.serve_forever, daemon=True).start()
        try:
            asyncio.run(run(args.phase, args.config_path, server.server_port))
        finally:
            server.shutdown()


if __name__ == "__main__":
    main()
