"""Synthetic ingress identity and callback markers. Not production auth."""

import json
import os
from base64 import urlsafe_b64decode
from functools import wraps
from hashlib import sha256
from secrets import compare_digest
from uuid import UUID

from fastapi import HTTPException, Request
from litellm.exceptions import ModifyResponseException
from litellm.integrations.custom_guardrail import CustomGuardrail
from litellm.integrations.custom_logger import CustomLogger
from litellm.proxy._types import UserAPIKeyAuth
from litellm.proxy.litellm_pre_call_utils import move_guardrails_to_metadata

G0_MODELS = ("router/auto", "route-small", "route-big")


async def fixture_auth(request: Request, api_key: str) -> UserAPIKeyAuth:
    # v1.109.0: proxy/auth/user_api_key_auth.py:2230-2263 calls custom auth
    # before the built-in master-key check.
    if not compare_digest(
        (api_key or "").encode(), os.environ["LITELLM_MASTER_KEY"].encode()
    ):
        raise HTTPException(401, "Invalid local ingress key")
    users = request.headers.getlist("x-gateway-user")
    groups = request.headers.getlist("x-gateway-group")
    if users != ["stub-user"] or groups != ["team-t2"]:
        raise HTTPException(403, "Unknown local ingress identity")
    user, group = users[0], groups[0]
    print("G0 identity " + json.dumps({"user": user, "group": group}), flush=True)
    hints = {
        label: sha256(value.encode()).hexdigest()
        for label in ("session", "agent")
        if (value := request.headers.get(f"x-claude-code-{label}-id")) is not None
    }
    # Record the fixture query as a flag and never log raw caller hints.
    beta_query = request.url.query == "beta=true"
    if hints or beta_query:
        print(
            "G0 client context " + json.dumps({**hints, "beta_query": beta_query}),
            flush=True,
        )
    return UserAPIKeyAuth(
        user_id=user, team_id=group, metadata={"tenant_id": "tenant-a"}
    )


class GatewayHookStub(CustomLogger):
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        print("G0 hook gateway-hook-stub", flush=True)
        request = data.get("proxy_server_request") or {}
        if (
            request.get("headers", {}).get("x-claude-code-agent-id")
            == "g0-pipeline-check"
        ):
            await trace_pipeline_fixture(data, request["body"], user_api_key_dict)
        if fixture_child(data) == "conformance-compatibility":
            from litellm.proxy.proxy_server import llm_router
            from router_adapter import _router_defaults_replay

            metadata = data["litellm_metadata"]
            metadata["fixture_replay_overlap"] = "request"
            view = {"litellm_metadata": dict(metadata)}
            replay = _router_defaults_replay(llm_router)
            assert replay is not None
            replay(view)
            metadata["fixture_replay_expected"] = replay_metadata(view)
            print(
                f"conformance compatibility rewrite {data['model'] == 'route-small'}",
                flush=True,
            )
        return data

    async def async_pre_call_deployment_hook(self, kwargs, call_type):
        if fixture_child(kwargs) == "conformance-compatibility":
            metadata = kwargs["litellm_metadata"]
            actual = replay_metadata(kwargs)
            same = actual[1] == "injected" and actual == metadata.get(
                "fixture_replay_expected"
            )
            print(f"conformance compatibility defaults {same}", flush=True)


def replay_metadata(data):
    metadata = data["litellm_metadata"]
    return [
        metadata.get("fixture_replay_overlap"),
        metadata.get("fixture_replay_default"),
    ]


async def trace_pipeline_fixture(data, body, token):
    # Replay the live resolver on scratch data, not the serving request.
    # v1.109.0: proxy/litellm_pre_call_utils.py:4160-4164,4290-4305.
    pipelines = {}
    for model in G0_MODELS:
        metadata = {"user_api_key_team_id": token.team_id}
        candidate = {"model": model, "litellm_metadata": metadata}
        if "tags" in body:
            candidate["tags"] = body["tags"]
        await move_guardrails_to_metadata(candidate, "litellm_metadata", token)
        pipelines[model] = [
            (policy, [step.guardrail for step in pipeline.steps])
            for policy, pipeline in metadata.get("_guardrail_pipelines", [])
        ]

    # Record only fixture model names, never arbitrary request payloads.
    model = data.get("model")
    fallbacks = data.get("fallbacks")
    if fallbacks not in (None, [], [{"model": "route-big"}]):
        fallbacks = "unexpected"
    print(
        "G0 route "
        + json.dumps(
            {
                "model": model if model in G0_MODELS else "unexpected",
                "fallbacks": fallbacks,
                "pipelines": pipelines,
            }
        ),
        flush=True,
    )


class TraceGuardrail(CustomGuardrail):
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        print(f"G0 hook {self.guardrail_name}", flush=True)
        if fixture_child(data) == "conformance-compatibility":
            print(f"conformance compatibility {self.guardrail_name}", flush=True)
        if (
            os.getenv("ROUTER_CONFORMANCE") == "routed"
            and self.guardrail_name == "fixture-sequential"
            and fixture_child(data) == "conformance-replacement"
        ):
            raise ModifyResponseException(
                "synthetic guardrail replacement",
                data["model"],
                data,
                self.guardrail_name,
            )


gateway_hook_stub = GatewayHookStub()


class StreamProbe(CustomLogger):
    # v1.109.0: proxy/proxy_server.py:10570 and proxy/utils.py:4730-4800.
    async def async_post_call_streaming_iterator_hook(
        self, user_api_key_dict, response, request_data
    ):
        decision = decision_of(request_data)
        terminal = None
        pending = b""
        try:
            async for chunk in response:
                if decision:
                    lines = (
                        pending + (chunk.encode() if isinstance(chunk, str) else chunk)
                    ).split(b"\n")
                    pending = lines.pop()
                    for line in lines:
                        if line.strip() in (b"event: message_stop", b"event: error"):
                            terminal = line.split()[1].decode()
                yield chunk
        finally:
            if decision:
                observe(decision, "iterator", terminal)

    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        from router_adapter import proxy_handler_instance

        counters = proxy_handler_instance.counters.snapshot()
        print("conformance counters " + json.dumps(counters), flush=True)
        return data


def decision_of(data):
    for name in ("litellm_metadata", "metadata"):
        if decision := ((data.get(name) or {}).get("spend_logs_metadata") or {}).get(
            "decision_id"
        ):
            return decision
    return None


def observe(decision, event, value):
    print(
        "conformance stream "
        + json.dumps({"decision": decision, "event": event, "value": value}),
        flush=True,
    )


stream_probe = StreamProbe()


def fixture_child(data):
    return ((data.get("proxy_server_request") or {}).get("headers") or {}).get(
        "x-claude-code-agent-id"
    )


def install_adapter_probe():
    # Exercise the real adapter's outer exception boundary, not an exception
    # that escapes it and is handled by the proxy.
    from router_adapter import proxy_handler_instance

    original = proxy_handler_instance._pre_call

    async def pre_call(token, data, call_type):
        if fixture_child(data) == "conformance-raise":
            raise RuntimeError("synthetic adapter failure")
        result = await original(token, data, call_type)
        if fixture_child(data) == "conformance-duplicate":
            result["litellm_metadata"]["fixture_duplicate_billing"] = True
        return result

    proxy_handler_instance._pre_call = pre_call

    enqueue = proxy_handler_instance._enqueue_outcome
    success = proxy_handler_instance.async_log_success_event
    failure = proxy_handler_instance.async_post_call_failure_hook

    def enqueue_outcome(payload):
        # Contract §7.5: bytes 49–64 hold the decision UUID. Do not record the receipt.
        receipt = payload["receipt"]
        decoded = urlsafe_b64decode(receipt + "=" * (-len(receipt) % 4))
        decision = str(UUID(bytes=decoded[49:65]))
        observe(decision, "outcome_enqueued:" + payload["kind"], True)
        return enqueue(payload)

    @wraps(success)
    async def log_success(kwargs, response_obj, start_time, end_time):
        result = await success(kwargs, response_obj, start_time, end_time)
        if decision := decision_of(kwargs.get("litellm_params") or {}) or decision_of(
            kwargs
        ):
            params = kwargs.get("litellm_params") or {}
            if (params.get("litellm_metadata") or {}).get("fixture_duplicate_billing"):
                await success(kwargs, response_obj, start_time, end_time)
                observe(decision, "duplicate", True)
            observe(decision, "billing", True)
        return result

    @wraps(failure)
    async def log_failure(
        request_data, original_exception, user_api_key_dict, traceback_str=None
    ):
        result = await failure(
            request_data, original_exception, user_api_key_dict, traceback_str
        )
        if isinstance(original_exception, ModifyResponseException) and (
            decision := decision_of(request_data)
        ):
            observe(decision, "replacement_hook", True)
        return result

    proxy_handler_instance._enqueue_outcome = enqueue_outcome
    proxy_handler_instance.async_log_success_event = log_success
    proxy_handler_instance.async_post_call_failure_hook = log_failure
