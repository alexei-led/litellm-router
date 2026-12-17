"""Passive measurements on the existing adapter client in one R1 fixture process."""

import resource
import time
from collections import deque
from contextlib import contextmanager
from contextvars import ContextVar
from importlib.metadata import version
from weakref import WeakSet

import httpx
from httpcore._async.connection import AsyncHTTPConnection
from httpcore._async.connection_pool import AsyncPoolRequest
from loop_lag import LoopLag

EXTENSION = "r1_preflow"
IO_STAGES = {
    "connection.connect_tcp": "connect",
    "http11.send_request_headers": "write_headers",
    "http11.send_request_body": "write_body",
    "http11.receive_response_headers": "receive_headers",
}


class CallTrace:
    def __init__(self, endpoint, attempt, wall_ns, start_ns):
        self.endpoint, self.attempt = endpoint, attempt
        self.wall_ns, self.start_ns = wall_ns, start_ns
        self.pool = None
        self.transport_ns: int | None = None
        self.key_reads = []
        self.pool_attempts = []
        self.io = []
        self.pending = {}

    def offset(self):
        return time.monotonic_ns() - self.start_ns

    def event(self, name):
        operation, _, state = name.rpartition(".")
        if (stage := IO_STAGES.get(operation)) is None:
            return
        now = self.offset()
        if state == "started":
            span = [stage, now, None, None]
            self.pending[stage] = span
            self.io.append(span)
        elif state in {"complete", "failed"} and (
            span := self.pending.pop(stage, None)
        ):
            span[2:] = now, state

    def finish(self, result):
        return {
            "endpoint": self.endpoint,
            "attempt": self.attempt,
            "wall_ns": self.wall_ns,
            "elapsed_ns": self.offset(),
            "result": result,
            "transport_ns": self.transport_ns,
            "key_reads_ns": self.key_reads,
            "pool": self.pool_attempts,
            "io": self.io,
        }


ACTIVE: ContextVar[CallTrace | None] = ContextVar("r1_preflow", default=None)


def pool_attempt(request, trace):
    attempt = {"queued_ns": trace.offset()}
    request._r1_attempt = attempt
    trace.pool_attempts.append(attempt)


@contextmanager
def observe_pool_requests(*, reasons=False):
    """Observe the pinned httpcore pool events without replacing its scheduler."""
    init = AsyncPoolRequest.__init__
    assign = AsyncPoolRequest.assign_to_connection
    clear = AsyncPoolRequest.clear_connection
    wait = AsyncPoolRequest.wait_for_connection
    has_expired = AsyncHTTPConnection.has_expired
    expired_connections = WeakSet()

    def expired(self):
        result = has_expired(self)
        if result:
            expired_connections.add(self)
        return result

    def initialized(self, request):
        init(self, request)
        if (trace := ACTIVE.get()) is not None and request.extensions.get(
            EXTENSION
        ) is trace:
            pool_attempt(self, trace)

    def assigned(self, connection):
        if (
            connection is not None
            and (attempt := getattr(self, "_r1_attempt", None)) is not None
        ):
            attempt["assigned_ns"] = self.request.extensions[EXTENSION].offset()
        return assign(self, connection)

    def cleared(self):
        if (attempt := getattr(self, "_r1_attempt", None)) is not None:
            if reasons:
                conn = self.connection
                if conn in expired_connections:
                    state = "expired_observed"
                elif conn is not None and conn.is_closed():
                    state = "closed"
                elif (
                    getattr(
                        getattr(getattr(conn, "_connection", None), "_state", None),
                        "name",
                        None,
                    )
                    == "ACTIVE"
                ):
                    state = "busy"
                else:
                    state = "unknown"
                # ConnectionNotAvailable has no reason field; this is observed state.
                attempt["state_at_clear"] = state
            pool_attempt(self, self.request.extensions[EXTENSION])
        return clear(self)

    async def waiting(self, timeout=None):
        attempt = getattr(self, "_r1_attempt", None)
        if attempt is None:
            return await wait(self, timeout=timeout)
        trace = self.request.extensions[EXTENSION]
        if self.connection is None:
            connections = trace.pool.connections
            attempt["waiting"] = {
                "connections": len(connections),
                "available": sum(conn.is_available() for conn in connections),
                "limit": trace.pool._max_connections,
            }
        try:
            return await wait(self, timeout=timeout)
        finally:
            attempt["wait_exit_ns"] = trace.offset()

    AsyncPoolRequest.__init__ = initialized
    AsyncPoolRequest.assign_to_connection = assigned
    AsyncPoolRequest.clear_connection = cleared
    AsyncPoolRequest.wait_for_connection = waiting
    if reasons:
        AsyncHTTPConnection.has_expired = expired
    try:
        yield
    finally:
        if reasons:
            AsyncHTTPConnection.has_expired = has_expired
        AsyncPoolRequest.__init__ = init
        AsyncPoolRequest.assign_to_connection = assign
        AsyncPoolRequest.clear_connection = clear
        AsyncPoolRequest.wait_for_connection = wait


class PreflowProbe:
    def __init__(self, adapter, trial=None):
        self.trial = trial
        self.trial_client: httpx.AsyncClient | None = None
        self.event_limits = None
        self.calls = deque(maxlen=32768)
        self.lag = LoopLag()
        self.call_drops = 0
        self.limits = None
        self.versions = {name: version(name) for name in ("httpx", "httpcore")}
        get_client, read_key = adapter._client, adapter._read_key
        observed_clients = WeakSet()

        def client():
            trace = ACTIVE.get()
            is_event = trace is not None and trace.endpoint != "route"
            use_trial = trace is not None and (
                trial == "keepalive"
                or (trial == "split" and is_event)
                or (trial == "route-no-idle" and not is_event)
            )
            if use_trial:
                if (instance := self.trial_client) is None:
                    kwargs = {}
                    if trial != "split":
                        kwargs["limits"] = httpx.Limits(
                            max_connections=100,
                            max_keepalive_connections=100
                            if trial == "keepalive"
                            else 0,
                        )
                    instance = self.trial_client = httpx.AsyncClient(
                        trust_env=False, timeout=1.0, **kwargs
                    )
            else:
                instance = get_client()
            if instance not in observed_clients:
                limits = self.observe_transport(instance._transport)
                if is_event and trial in {"split", "route-no-idle"}:
                    self.event_limits = limits
                else:
                    self.limits = limits
                observed_clients.add(instance)
            return instance

        def key():
            if (trace := ACTIVE.get()) is None:
                return read_key()
            start = trace.offset()
            try:
                return read_key()
            finally:
                trace.key_reads.append(trace.offset() - start)

        adapter._client = client
        adapter._read_key = key

    def observe_transport(self, transport):
        send, pool = transport.handle_async_request, transport._pool
        limits = {
            "max_connections": pool._max_connections,
            "max_keepalive_connections": pool._max_keepalive_connections,
            "keepalive_expiry_s": pool._keepalive_expiry,
        }

        async def measured(request):
            trace = ACTIVE.get()
            if trace is None:
                return await send(request)
            trace.transport_ns = trace.offset()
            trace.pool = pool
            original = request.extensions.get("trace")

            async def on_event(name, info):
                trace.event(name)
                if original is not None:
                    await original(name, info)

            request.extensions[EXTENSION] = trace
            request.extensions["trace"] = on_event
            try:
                return await send(request)
            finally:
                request.extensions.pop(EXTENSION)
                if original is None:
                    request.extensions.pop("trace")
                else:
                    request.extensions["trace"] = original

        transport.handle_async_request = measured
        return limits

    async def close_trial(self):
        if self.trial_client is not None:
            await self.trial_client.aclose()

    @contextmanager
    def active(self):
        with observe_pool_requests(reasons=self.trial is not None), self.lag.active():
            yield

    def begin(self, endpoint, attempt, wall_ns, start_ns):
        trace = CallTrace(endpoint, attempt, wall_ns, start_ns)
        return trace, ACTIVE.set(trace)

    def end(self, scope, result):
        trace, token = scope
        ACTIVE.reset(token)
        if len(self.calls) == self.calls.maxlen:
            self.call_drops += 1
        self.calls.append(trace.finish(result))

    def snapshot(self, samples):
        usage = resource.getrusage(resource.RUSAGE_SELF)
        return {
            "versions": self.versions,
            "limits": self.limits,
            "event_limits": self.event_limits,
            "trial": self.trial,
            "cpu_s": usage.ru_utime + usage.ru_stime,
            "call_drops": self.call_drops,
            "calls": list(self.calls) if samples else [],
        } | self.lag.snapshot(samples)
