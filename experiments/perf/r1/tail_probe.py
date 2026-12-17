"""Join synthetic client slots to proxy timings without recording request data."""

import asyncio
import sys
import time
from collections import deque
from contextlib import contextmanager
from contextvars import ContextVar
from functools import wraps
from uuid import UUID

HEADER = b"x-r1-slot"
TOOL = 3


def active_trace(*, provider=False):
    trace = ACTIVE.get()
    if trace is None or not trace.active:
        return None
    # A background sender can inherit the request context that starts its task.
    task = asyncio.current_task()
    return (
        trace
        if task is trace.task or (provider and task is trace.provider_task)
        else None
    )


class Trace:
    def __init__(self, slot):
        self.slot = slot
        self.task = asyncio.current_task()
        self.wall_ns = time.time_ns()
        self.start = time.monotonic_ns()
        self.attempt: str | None = None
        self.open = {}
        self.spans = []
        self.cpu_marks = {}
        self.provider_calls = []
        self.provider_tasks = []
        self.provider_task: asyncio.Task | None = None
        self.provider_yield_ns: int | None = None
        self.provider_suspended_ns = 0
        self.active = True

    def offset(self):
        return time.monotonic_ns() - self.start

    def snapshot(self):
        return {
            "slot": self.slot,
            "wall_ns": self.wall_ns,
            "attempt": self.attempt,
            "spans": self.spans,
            "cpu_marks": self.cpu_marks,
            "provider_calls": self.provider_calls,
            "provider_tasks": self.provider_tasks,
            "unfinished": len(self.open),
        }


ACTIVE: ContextVar[Trace | None] = ContextVar("r1_tail_trace", default=None)


def observed_sync(function, stage):
    @wraps(function)
    def observed(*args, **kwargs):
        if (trace := active_trace()) is None:
            return function(*args, **kwargs)
        wall = trace.offset()
        cpu = time.thread_time_ns()
        try:
            return function(*args, **kwargs)
        finally:
            trace.spans.append(
                (stage, wall, trace.offset(), time.thread_time_ns() - cpu)
            )

    return observed


class ModuleFunction:
    """Time only calls through the adapter's module binding, not stdlib internals."""

    def __init__(self, module, name, label):
        self.module = module
        setattr(self, name, observed_sync(getattr(module, name), label))

    def __getattr__(self, name):
        return getattr(self.module, name)


class TailProbe:
    def __init__(self, app, logging, adapter=None):
        self.app = app
        self.rows = deque(maxlen=16384)
        self.drops = 0
        self.stages = {self.invoke.__code__: "proxy"}
        self.json_caller = None
        for name in (
            "pre_call_hook",
            "post_call_success_hook",
            "post_call_response_headers_hook",
        ):
            self.stages[getattr(logging, name).__code__] = name
        if adapter is not None:
            from httpcore._async.connection_pool import AsyncConnectionPool
            from httpcore._async.http11 import AsyncHTTP11Connection
            from httpx import AsyncHTTPTransport

            self.stages[AsyncHTTPTransport.handle_async_request.__code__] = (
                "httpx_transport"
            )
            self.stages[
                AsyncConnectionPool._assign_requests_to_connections.__code__
            ] = "pool_assign"
            for attr, stage in (
                ("_send_request_headers", "write_headers"),
                ("_send_request_body", "write_body"),
            ):
                self.stages[getattr(AsyncHTTP11Connection, attr).__code__] = stage
            module = sys.modules[type(adapter).__module__]
            for attr, name in (
                ("_pre_call", "adapter_hook"),
                ("_post_route", "route"),
                ("_load_team", "load_team"),
                ("_guard", "guard"),
                ("_apply", "apply"),
                ("_signed_headers", "signed_headers"),
                ("_read_key", "key_read"),
            ):
                self.stages[getattr(adapter, attr).__code__] = name
            for name, label in (
                ("project_request", "projection"),
                ("sign", "hmac"),
                ("validate_route_reply", "validate_reply"),
            ):
                self.stages[getattr(module, name).__code__] = label
            module.__dict__["copy"] = ModuleFunction(
                module.copy, "deepcopy", "deepcopy"
            )
            module.__dict__["json"] = ModuleFunction(module.json, "dumps", "serialize")

    @contextmanager
    def active(self):
        mon = sys.monitoring
        events = mon.events

        def start(code, _offset):
            stage = self.stages[code]
            if stage == "provider_prepare":
                trace = ACTIVE.get()
                if trace is None or not trace.active:
                    return
                trace.provider_task = asyncio.current_task()
            elif (
                trace := active_trace(provider=stage.startswith("provider_"))
            ) is None:
                return
            frame = sys._getframe(1)
            if stage == "provider_json" and (
                frame.f_back is None or frame.f_back.f_code is not self.json_caller
            ):
                return
            if stage in {
                "httpx_transport",
                "pool_assign",
                "write_headers",
                "write_body",
            }:
                route = next(
                    (span for span in trace.open.values() if span[0] == "route"), None
                )
                if route is None:
                    return
                if (
                    stage == "httpx_transport"
                    and "pre_transport" not in trace.cpu_marks
                ):
                    hook = next(
                        (
                            span
                            for span in trace.open.values()
                            if span[0] == "adapter_hook"
                        ),
                        None,
                    )
                    if hook is not None:
                        trace.cpu_marks["pre_transport"] = (
                            hook[2] + time.thread_time_ns() - hook[3]
                        )
            if stage == "route":
                attempt = frame.f_locals["payload"].get("attempt_id")
                # An opaque internal UUID is the only field copied out of the call.
                if isinstance(attempt, str):
                    try:
                        trace.attempt = str(UUID(attempt))
                    except ValueError:
                        pass
            trace.open[id(frame)] = [stage, trace.offset(), 0, time.thread_time_ns()]

        def resume(code, *_args):
            if (
                code in self.stages
                and (trace := active_trace(provider=True)) is not None
                and (span := trace.open.get(id(sys._getframe(1)))) is not None
            ):
                span[3] = time.thread_time_ns()
                if (
                    span[0] == "provider_prepare"
                    and trace.provider_yield_ns is not None
                ):
                    trace.provider_suspended_ns += (
                        trace.offset() - trace.provider_yield_ns
                    )
                    trace.provider_yield_ns = None

        def suspend(*_args):
            if (trace := active_trace(provider=True)) is not None and (
                span := trace.open.get(id(sys._getframe(1)))
            ) is not None:
                span[2] += time.thread_time_ns() - span[3]
                if span[0] == "provider_prepare":
                    trace.provider_yield_ns = trace.offset()

        def finish(code, *_args):
            if (
                code in self.stages
                and (trace := active_trace(provider=True)) is not None
                and (span := trace.open.pop(id(sys._getframe(1)), None)) is not None
            ):
                stage, wall, cpu, resumed = span
                now = time.thread_time_ns()
                trace.spans.append((stage, wall, trace.offset(), cpu + now - resumed))
                if stage == "httpx_transport":
                    route = next(
                        (row for row in trace.open.values() if row[0] == "route"), None
                    )
                    if route is not None:
                        trace.cpu_marks["route_through_headers"] = (
                            route[2] + now - route[3]
                        )

        callbacks = {
            events.PY_START: start,
            events.PY_RESUME: resume,
            events.PY_THROW: resume,
            events.PY_YIELD: suspend,
            events.PY_RETURN: finish,
            events.PY_UNWIND: finish,
        }
        mon.use_tool_id(TOOL, "R1 tail attribution")
        try:
            for event, callback in callbacks.items():
                mon.register_callback(TOOL, event, callback)
            # CPython 3.13 does not support these two events in local masks.
            global_events = events.PY_THROW | events.PY_UNWIND
            mon.set_events(TOOL, global_events)
            for code in self.stages:
                mon.set_local_events(TOOL, code, sum(callbacks) & ~global_events)
            yield
        finally:
            mon.set_events(TOOL, 0)
            for code in self.stages:
                mon.set_local_events(TOOL, code, 0)
            for event in callbacks:
                mon.register_callback(TOOL, event, None)
            mon.free_tool_id(TOOL)

    async def invoke(self, scope, receive, send):
        await self.app(scope, receive, send)

    async def __call__(self, scope, receive, send):
        if scope["type"] != "http" or scope["path"] != "/v1/messages":
            await self.app(scope, receive, send)
            return
        slots = [value for key, value in scope["headers"] if key == HEADER]
        if not slots:
            await self.app(scope, receive, send)
            return
        scope = scope | {
            "headers": [
                (key, value) for key, value in scope["headers"] if key != HEADER
            ]
        }
        if len(slots) != 1 or not (1 <= len(slots[0]) <= 8 and slots[0].isdigit()):
            await self.app(scope, receive, send)
            return
        trace = Trace(int(slots[0]))
        token = ACTIVE.set(trace)
        try:
            await self.invoke(scope, receive, send)
        finally:
            trace.active = False
            ACTIVE.reset(token)
            if len(self.rows) == self.rows.maxlen:
                self.drops += 1
            self.rows.append(trace.snapshot())

    def snapshot(self):
        return {"trace_drops": self.drops, "requests": list(self.rows)}
