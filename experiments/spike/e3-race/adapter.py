"""Callback probe; not the production adapter."""

import asyncio
import hashlib
import json
import os
import uuid

import httpx
from litellm.integrations.custom_logger import CustomLogger


class Probe(CustomLogger):
    async def send(self, endpoint, **body):
        async with httpx.AsyncClient(trust_env=False, timeout=5) as client:
            reply = await client.post(
                f"{os.environ['E3_SERVICE']}/v1/{endpoint}",
                json={"replica": os.environ["E3_REPLICA"], **body},
            )
            reply.raise_for_status()
            return reply.json() if reply.content else None

    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        if call_type != "anthropic_messages" or data.get("model") != "router/auto":
            return data
        metadata = data["litellm_metadata"]
        session = metadata["headers"]["x-claude-code-session-id"]
        messages = data["messages"]
        attempt = str(uuid.uuid7())
        decision = await self.send(
            "route", session=session, attempt=attempt, messages=messages
        )
        assert isinstance(decision, dict)
        if decision["model"] == "missing-group":
            await self.send(
                "outcome",
                receipt=decision["receipt"],
                kind="apply_rejected",
                reject_check=1,
            )
            return data
        data["model"] = decision["model"]
        if decision.get("fallback"):
            data["fallbacks"] = [{"model": decision["fallback"]}]
        metadata["spend_logs_metadata"] = {
            "requested_model": "router/auto",
            "attempt_id": attempt,
        }
        metadata["e3"] = {
            "receipt": decision["receipt"],
            "delay": decision.get("delay", 0),
        }
        return data

    async def async_post_call_failure_deployment_hook(
        self, request_data, exception, call_type, fallback_depth=None
    ):
        metadata = request_data.get("litellm_metadata")
        if not isinstance(metadata, dict):
            return
        probe = metadata.get("e3")
        if probe:
            await self.send(
                "attempt",
                receipt=probe["receipt"],
                model_group=metadata.get("model_group"),
                model_id=(metadata.get("model_info") or {}).get("id"),
                model_arg=request_data.get("model"),
                fallback_depth=fallback_depth,
                status=getattr(exception, "status_code", None),
                upstream_status=getattr(
                    getattr(exception, "response", None), "status_code", None
                ),
                error_class=type(exception).__name__,
            )

    async def async_log_failure_event(self, kwargs, response_obj, start_time, end_time):
        probe = (kwargs.get("litellm_params", {}).get("litellm_metadata") or {}).get(
            "e3"
        )
        if probe:
            await self.send("outcome", receipt=probe["receipt"], kind="failure")

    async def async_log_success_event(self, kwargs, response_obj, start_time, end_time):
        probe = (kwargs.get("litellm_params", {}).get("litellm_metadata") or {}).get(
            "e3"
        )
        if not probe:
            return
        payload = kwargs.get("standard_logging_object") or {}
        message = response_obj.choices[0].message
        ids = [tool.id for tool in message.tool_calls or []]
        # Compact JSON is a spike convention; draft 1 does not specify ID framing.
        material = (
            json.dumps(ids, separators=(",", ":"))
            if ids
            else (message.content or "")[:512]
        )
        if probe["delay"]:
            await asyncio.sleep(probe["delay"])
        await self.send(
            "outcome",
            receipt=probe["receipt"],
            kind="success",
            served={
                key: payload.get(key) for key in ("model_group", "model_id", "api_base")
            },
            output_fingerprint=hashlib.sha256(material.encode()).hexdigest(),
            response_shape=type(response_obj).__name__,
            tool_ids=ids,
        )


probe = Probe()
