"""Capture selected callback fields; never serialize exceptions or request headers."""

import asyncio
from collections.abc import Mapping
from time import monotonic_ns

import httpx
from litellm.integrations.custom_logger import CustomLogger

ALIAS = "router/auto"
PRIMARY = "route-b"
FALLBACK = "route-c"
THINKING = {"type": "adaptive"}
OUTPUT_CONFIG = {"effort": "high"}
STAMP = "e11_probe"
QUEUE_SIZE = 256


def error_fields(exc):
    response = getattr(exc, "response", None)
    context = getattr(exc, "__context__", None)
    body_type = None
    if isinstance(response, httpx.Response) and response.is_stream_consumed:
        try:
            body = response.json()
            if isinstance(body, dict) and isinstance(body.get("error"), dict):
                body_type = body["error"].get("type")
        except (ValueError, httpx.ResponseNotRead):
            pass
    return {
        "exception_class": type(exc).__name__,
        "status_code": getattr(exc, "status_code", None),
        "response_status": getattr(response, "status_code", None),
        "response_error_type": body_type,
        "body_type": type(getattr(exc, "body", None)).__name__,
        "context_class": type(context).__name__,
        "context_status": getattr(context, "status_code", None),
        "context_status_synthesized": getattr(
            context, "status_code_is_synthesized", None
        ),
        "context_marker": (getattr(context, "headers", None) or {}).get("x-e11-mock"),
        "cause_status": getattr(getattr(exc, "__cause__", None), "status_code", None),
        "original_exception_status": getattr(
            getattr(exc, "original_exception", None), "status_code", None
        ),
        "debug_info_present": bool(getattr(exc, "litellm_debug_info", None)),
        "response_marker": getattr(response, "headers", {}).get("x-e11-mock"),
    }


def metadata(data):
    for key in ("litellm_metadata", "metadata"):
        if isinstance(bucket := data.get(key), Mapping) and STAMP in bucket:
            return bucket
    return {}


def markers(text):
    return [
        label
        for label in ("overloaded_error", "api_error", "rate_limit_error")
        if label in (text or "")
    ]


class Probe(CustomLogger):
    def __init__(self):
        super().__init__()
        self.events = []
        self.queue = asyncio.Queue(maxsize=QUEUE_SIZE)
        self.dropped = 0
        self.sent = 0
        self.peak = 0
        self.client: httpx.AsyncClient | None = None
        self.stub = ""

    async def post(self, endpoint, body):
        assert self.client is not None
        async with asyncio.timeout(1):
            response = await self.client.post(f"{self.stub}/v1/{endpoint}", json=body)
            response.raise_for_status()

    async def drain(self):
        while True:
            item = await self.queue.get()
            try:
                await self.post("outcome", item)
                self.sent += 1
            finally:
                self.queue.task_done()

    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        if call_type != "anthropic_messages":
            return data
        label = data["messages"][0]["content"]
        count = len(data["messages"])
        model = data.get("model")
        lag = label.startswith("lag-")
        if not lag:
            self.events.append({"hook": "pre", "stamp": [label, count], "model": model})
        if model != ALIAS:
            return data
        data["litellm_metadata"][STAMP] = [label, count]
        data["model"] = PRIMARY
        if lag:
            await self.post("route", {"label": label, "count": count})
        else:
            data["thinking"] = THINKING.copy()
            data["output_config"] = OUTPUT_CONFIG.copy()
            if "-C" in label:
                data["fallbacks"] = [{"model": FALLBACK}]
        return data

    async def async_post_call_failure_deployment_hook(
        self, request_data, exception, call_type, fallback_depth=None
    ):
        bucket = metadata(request_data)
        model_info = request_data.get("model_info")
        self.events.append(
            {
                "hook": "deployment_failure",
                "stamp": bucket.get(STAMP),
                "group": bucket.get("model_group"),
                "model_id": model_info.get("id")
                if isinstance(model_info, Mapping)
                else None,
                "depth": fallback_depth,
                "call_type": str(call_type),
                **error_fields(exception),
            }
        )

    async def async_log_failure_event(self, kwargs, response_obj, start_time, end_time):
        bucket = metadata(kwargs.get("litellm_params") or {})
        payload = kwargs.get("standard_logging_object") or {}
        error = payload.get("error_information") or {}
        self.events.append(
            {
                "hook": "log_failure",
                "stamp": bucket.get(STAMP),
                "group": payload.get("model_group"),
                "attempted_fallbacks": bucket.get("attempted_fallbacks"),
                "error_code": error.get("error_code"),
                "normalized_error": error.get("normalized_error"),
                "message_markers": markers(error.get("error_message")),
                "error_str_markers": markers(payload.get("error_str")),
                "exception_status": kwargs.get("exception_status"),
                "response_obj_type": type(response_obj).__name__,
                **error_fields(kwargs.get("exception")),
            }
        )

    async def async_post_call_failure_hook(
        self, request_data, original_exception, user_api_key_dict, traceback_str=None
    ):
        bucket = metadata(request_data)
        self.events.append(
            {
                "hook": "proxy_failure",
                "stamp": bucket.get(STAMP),
                **error_fields(original_exception),
            }
        )

    async def async_post_call_response_headers_hook(
        self,
        data,
        user_api_key_dict,
        response,
        request_headers=None,
        litellm_call_info=None,
    ):
        bucket = metadata(data)
        stamp = bucket.get(STAMP)
        if stamp and not stamp[0].startswith("lag-"):
            self.events.append({"hook": "headers", "stamp": stamp})

    async def async_log_success_event(self, kwargs, response_obj, start_time, end_time):
        t1 = monotonic_ns()
        bucket = metadata(kwargs.get("litellm_params") or {})
        stamp = bucket.get(STAMP)
        if stamp and stamp[0].startswith("lag-"):
            if self.queue.full():
                self.queue.get_nowait()
                self.queue.task_done()
                self.dropped += 1
            self.queue.put_nowait({"label": stamp[0], "count": stamp[1], "t1": t1})
            self.peak = max(self.peak, self.queue.qsize())
        else:
            payload = kwargs.get("standard_logging_object") or {}
            self.events.append(
                {
                    "hook": "log_success",
                    "stamp": stamp,
                    "group": payload.get("model_group"),
                    "model_id": payload.get("model_id"),
                    "attempted_fallbacks": bucket.get("attempted_fallbacks"),
                }
            )


probe = Probe()
