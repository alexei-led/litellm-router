"""Observe the local provider path of a traced synthetic Messages request."""

import asyncio
import json
import time
from contextlib import ExitStack, contextmanager
from functools import wraps

from loop_lag import LoopLag
from tail_probe import ACTIVE, active_trace

DEPLOYMENTS = frozenset(
    {"alias-a", "alias-b", "route-small", "route-big", "route-other"}
)
PROVIDER_HOST = "fake-provider"
PROVIDER_SLOT = "x-r1-provider-slot"
EVENTS = frozenset(
    {
        "connection.connect_tcp.started",
        "connection.connect_tcp.complete",
        "http11.send_request_headers.started",
        "http11.send_request_body.complete",
        "http11.receive_response_headers.complete",
        "http11.receive_response_body.complete",
    }
)


def match_provider_shape(data):
    # Match the fixture catalog without changing the routing target. The adapter
    # also materializes metadata, which LiteLLM serializes as an empty object.
    return {
        "metadata": {},
        **data,
        "thinking": {"type": "adaptive"},
        "output_config": {**(data.get("output_config") or {}), "effort": "low"},
    }


class ProviderProbe:
    def __init__(self, tail, logging, *, match_shape=False):
        import httpx
        from litellm.llms.anthropic.messages.native.transformation import (
            AnthropicMessagesConfig,
        )
        from litellm.llms.custom_httpx.llm_http_handler import BaseLLMHTTPHandler
        from litellm.proxy import common_request_processing as processing

        self.tail = tail
        tail.stages[
            AnthropicMessagesConfig.transform_anthropic_messages_request.__code__
        ] = "provider_transform"
        tail.stages[json.dumps.__code__] = "provider_json"
        tail.json_caller = BaseLLMHTTPHandler.async_anthropic_messages_handler.__code__

        self.client = httpx.AsyncClient
        self.processing = processing
        self.logging = logging
        self.match_shape = match_shape
        self.lag = LoopLag()
        tail.stages[processing.route_request.__code__] = "provider_dispatch"

    @contextmanager
    def active(self):
        send = self.client.send
        run = self.processing.with_proxy_compaction_executor

        @wraps(send)
        async def observed_send(client, request, *args, **kwargs):
            trace = ACTIVE.get()
            if (
                trace is None
                or not trace.active
                or (request.url.host, request.url.port, request.method)
                != (PROVIDER_HOST, 8000, "POST")
            ):
                return await send(client, request, *args, **kwargs)
            stamp = {"start_ns": trace.offset(), "events": {}}
            if trace.provider_task is asyncio.current_task():
                pending = next(
                    (
                        span
                        for span in trace.open.values()
                        if span[0] == "provider_prepare"
                    ),
                    None,
                )
                if pending is not None:
                    _, started, cpu, resumed = pending
                    stamp["preparation"] = {
                        "start_ns": started,
                        "cpu_ns": cpu + time.thread_time_ns() - resumed,
                        "suspended_ns": trace.provider_suspended_ns,
                    }
            trace.provider_calls.append(stamp)
            request.headers[PROVIDER_SLOT] = str(trace.slot)
            original = request.extensions.get("trace")

            async def events(name, info):
                if name in EVENTS:
                    stamp["events"][name] = trace.offset()
                if original is not None:
                    await original(name, info)

            request.extensions["trace"] = events
            try:
                result = await send(client, request, *args, **kwargs)
                stamp["status"] = result.status_code
                return result
            finally:
                stamp["send_exit_ns"] = trace.offset()

        async def observed_task(*args, **kwargs):
            trace = ACTIVE.get()
            if trace is None or not trace.active:
                return await run(*args, **kwargs)
            stamp = {"start_ns": trace.offset()}
            trace.provider_tasks.append(stamp)
            try:
                result = await run(*args, **kwargs)
                metadata = getattr(result, "_hidden_params", None)
                model_id = (
                    metadata.get("model_id") if isinstance(metadata, dict) else None
                )
                if isinstance(model_id, str):
                    stamp["deployment"] = (
                        model_id if model_id in DEPLOYMENTS else "other"
                    )
                return result
            finally:
                stamp["ready_ns"] = trace.offset()

        pre_call = self.logging.pre_call_hook

        @wraps(pre_call)
        async def shaped_pre_call(*args, **kwargs):
            data = await pre_call(*args, **kwargs)
            return match_provider_shape(data) if active_trace() is not None else data

        with ExitStack() as stack:
            stack.enter_context(self.lag.active())
            stages = self.tail.stages
            stages[observed_task.__code__] = "provider_prepare"
            stack.callback(stages.pop, observed_task.__code__)
            self.client.send = observed_send
            stack.callback(setattr, self.client, "send", send)
            self.processing.with_proxy_compaction_executor = observed_task
            stack.callback(
                setattr, self.processing, "with_proxy_compaction_executor", run
            )
            if self.match_shape:
                self.logging.pre_call_hook = shaped_pre_call
                stack.callback(setattr, self.logging, "pre_call_hook", pre_call)
            yield
