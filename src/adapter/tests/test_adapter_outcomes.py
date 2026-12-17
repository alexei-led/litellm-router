"""Exercise the adapter with the pinned proxy and synthetic HTTP boundaries."""

import asyncio
import base64
import hashlib

import pytest
from adapter_test_support import (
    keyword_case,
    load,
    snapshot_hook_body,
)


def test_breaker_rolling_window_and_single_probe(modules):
    adapter, _ = modules
    now = 0.0
    breaker = adapter.CircuitBreaker(clock=lambda: now)
    first = breaker.allow()
    assert first is not None
    breaker.record_failure(first)
    now = 11
    for _ in range(4):
        assert breaker.allow() == first
        breaker.record_failure(first)
        breaker.record_success(first)
    assert breaker.allow() == first
    breaker.record_failure(first)
    assert breaker.allow() is None
    now = 16
    probe = breaker.allow()
    assert probe is not None and probe != first
    breaker.record_success(first)
    assert breaker.allow() is None
    breaker.record_failure(probe)
    now = 21
    probe = breaker.allow()
    assert probe is not None
    breaker.record_success(probe)
    assert breaker.allow() is not None


def test_queue_drops_oldest_without_waiting(modules):
    adapter, _ = modules
    sent = []
    counters = adapter.Counters()

    async def send(path, body):
        sent.append((path, body["sequence"]))

    async def run():
        queue = adapter.EventQueue(
            send, size=256, timeout_seconds=1.0, counters=counters
        )
        for index in range(259):
            queue.put("/v1/outcome", {"sequence": index})
        assert not sent
        await queue.aclose()

    asyncio.run(run())
    assert counters.get("queue_dropped") == 3
    assert sent == [("/v1/outcome", index) for index in range(3, 259)]


@pytest.mark.parametrize("size", (2, 4))
def test_queue_orders_scope_across_attempts_and_drops_global_oldest(modules, size):
    adapter, _ = modules
    first_scope = base64.urlsafe_b64encode(b"\x01" + b"a" * 32).decode()
    other_scope = base64.urlsafe_b64encode(b"\x01" + b"b" * 32).decode()
    started, sent = [], []
    counters = adapter.Counters()

    async def run():
        entered, release, other_done = asyncio.Event(), asyncio.Event(), asyncio.Event()

        async def send(path, body):
            index = body["index"]
            started.append((path, index))
            if index == 0:
                entered.set()
                await release.wait()
            sent.append(index)
            if index == 2:
                other_done.set()

        queue = adapter.EventQueue(
            send, size=size, timeout_seconds=10, counters=counters, senders=2
        )
        try:
            queue.put("/v1/attempt", {"receipt": first_scope + "attempt0", "index": 0})
            await asyncio.wait_for(entered.wait(), 5)
            queue.put("/v1/outcome", {"receipt": first_scope + "attempt1", "index": 1})
            queue.put("/v1/outcome", {"receipt": other_scope + "attempt2", "index": 2})
            queue.put("/v1/outcome", {"receipt": first_scope + "attempt3", "index": 3})
            await asyncio.wait_for(other_done.wait(), 5)
            assert started == [("/v1/attempt", 0), ("/v1/outcome", 2)]
            assert sent == [2]
        finally:
            release.set()
            await queue.aclose()

    asyncio.run(run())
    assert sent == ([2, 0, 3] if size == 2 else [2, 0, 1, 3])
    assert counters.snapshot() == ({"queue_dropped": 1} if size == 2 else {})


def test_queue_timeout_releases_scope(modules):
    adapter, _ = modules
    counters = adapter.Counters()
    scope = base64.urlsafe_b64encode(b"\x01" + b"a" * 32).decode()
    events = []

    async def run():
        async def send(path, _body):
            if path == "/v1/attempt":
                try:
                    await asyncio.Event().wait()
                finally:
                    events.append("attempt cancelled")
            else:
                events.append("outcome sent")

        queue = adapter.EventQueue(
            send, size=2, timeout_seconds=0.01, counters=counters, senders=2
        )
        queue.put("/v1/attempt", {"receipt": scope + "attempt"})
        queue.put("/v1/outcome", {"receipt": scope + "outcome"})
        async with asyncio.timeout(2):
            await queue.aclose()

    asyncio.run(run())
    assert events == ["attempt cancelled", "outcome sent"]
    assert counters.snapshot() == {"event_send_failure": 1}


def test_queue_observer_cannot_suppress_delivery(modules):
    adapter, _ = modules
    sent = []
    waits = []
    counters = adapter.Counters()

    async def send(path, _body):
        sent.append(path)

    def observe(path, _body, wait_ns):
        waits.append((path, wait_ns))
        raise ValueError("fixture observer fault")

    async def run():
        queue = adapter.EventQueue(send, size=1, timeout_seconds=1.0, counters=counters)
        queue.observe_wait = observe
        queue.put("/v1/outcome", {})
        await queue.aclose()

    asyncio.run(run())
    assert sent == ["/v1/outcome"]
    assert len(waits) == 1 and waits[0][0] == sent[0] and waits[0][1] >= 0
    assert counters.snapshot() == {"queue_observer_error": 1}


def test_timeout_and_open_breaker_skip_route(modules, proxy_case, monkeypatch):
    import httpx

    adapter, _ = modules
    cb, _, setup = proxy_case
    case = load("route/keyword.json")
    now = 0.0
    calls = 0

    async def service(_request):
        nonlocal calls
        calls += 1
        if calls == 1:
            await asyncio.Event().wait()
        return httpx.Response(503)

    async def run():
        nonlocal now
        token = await setup(case)
        body = case["input"]["body"]
        monkeypatch.setattr(cb, "breaker", adapter.CircuitBreaker(clock=lambda: now))
        async with httpx.AsyncClient(transport=httpx.MockTransport(service)) as client:
            monkeypatch.setattr(cb, "_http_client", client)
            async with asyncio.timeout(2):
                for _ in range(6):
                    assert (
                        await cb.async_pre_call_hook(
                            token, None, body, "anthropic_messages"
                        )
                        is body
                    )
            assert calls == 5
            assert cb.counters.get("route_timeout") == 1
            assert cb.counters.get("unverified_alias_passthrough") == 6
            now = 5
            assert (
                await cb.async_pre_call_hook(token, None, body, "anthropic_messages")
                is body
            )
            assert calls == 6

    asyncio.run(run())


def test_stream_billing_success_and_unverified_failure_do_not_settle(proxy_case):
    cb, wire, setup = proxy_case
    case = keyword_case(wire)

    async def run():
        token = await setup(case)
        body = snapshot_hook_body({**case["input"]["body"], "stream": True})
        try:
            routed = await cb.async_pre_call_hook(
                token, None, body, "anthropic_messages"
            )
            assert routed["model"] == "route-small"
            await cb.async_log_success_event(
                {"litellm_metadata": routed["litellm_metadata"], "stream": False},
                {},
                None,
                None,
            )
            assert cb.counters.get("stream_success_logged") == 1
            await cb.async_log_failure_event({}, None, None, None)
            await cb.async_post_call_failure_hook(
                routed, RuntimeError("not an upstream HTTP error"), token
            )
            await cb.drain()
            assert not wire.events
            assert cb.counters.get("failure_log_event") == 1
            assert cb.counters.get("failure_hook_unverified") == 1
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize("status", [400, 503])
def test_only_service_failure_opens_breaker_and_cancel_releases_probe(
    status, proxy_case, modules, monkeypatch
):
    import httpx

    adapter, _ = modules
    cb, _, setup = proxy_case
    case = load("route/keyword.json")
    now = 0.0
    calls = 0
    entered = None

    async def transport(_request):
        nonlocal calls
        calls += 1
        if status == 503 and calls == 6:
            assert entered is not None
            entered.set()
            await asyncio.Future()
        return httpx.Response(status)

    async def run():
        nonlocal now, entered
        entered = asyncio.Event()
        token = await setup(case)
        body = case["input"]["body"]
        monkeypatch.setattr(cb, "breaker", adapter.CircuitBreaker(clock=lambda: now))
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(transport)
        ) as client:
            monkeypatch.setattr(cb, "_http_client", client)
            for _ in range(5):
                assert (
                    await cb.async_pre_call_hook(
                        token, None, body, "anthropic_messages"
                    )
                    is body
                )
            if status == 503:
                now = 5
                task = asyncio.create_task(
                    cb.async_pre_call_hook(token, None, body, "anthropic_messages")
                )
                await entered.wait()
                task.cancel()
                with pytest.raises(asyncio.CancelledError):
                    await task
                assert cb.counters.get("unverified_alias_passthrough") == 5
            assert (
                await cb.async_pre_call_hook(token, None, body, "anthropic_messages")
                is body
            )
            assert calls == (7 if status == 503 else 6)

    asyncio.run(run())


@pytest.mark.parametrize(
    ("usage", "expected_output"),
    [
        ({"input_tokens": 7}, None),
        ({"cache_read_input_tokens": 5}, None),
        ({"prompt_tokens": 7, "completion_tokens": None}, None),
        ({"input_tokens": 7, "output_tokens": False}, None),
        ({"input_tokens": 7, "output_tokens": 0}, 0),
        ({"input_tokens": 7, "output_tokens": 0, "completion_tokens": 3}, 0),
        ({"prompt_tokens": 7, "completion_tokens": 0}, 0),
        ({"prompt_tokens": 7, "output_tokens": None, "completion_tokens": 3}, 3),
    ],
)
def test_success_outcome_requires_reported_output(usage, expected_output, proxy_case):
    cb, wire, setup = proxy_case
    case = keyword_case(wire)

    async def run():
        token = await setup(case)
        body = snapshot_hook_body(case["input"]["body"])
        try:
            routed = await cb.async_pre_call_hook(
                token, None, body, "anthropic_messages"
            )
            await cb.async_log_success_event(
                {
                    "litellm_metadata": routed["litellm_metadata"],
                    "standard_logging_object": {
                        "model_group": routed["model"],
                        "model_id": "route-small",
                        "api_base": "http://127.0.0.1/route-small",
                        "metadata": {"usage_object": usage},
                    },
                },
                {},
                None,
                None,
            )
            await cb.drain()
            [(path, outcome)] = wire.events
            assert (path, outcome["kind"]) == ("/v1/outcome", "success")
            assert outcome["served"]["model_group"] == "route-small"
            if expected_output is None:
                assert outcome["usage"] is None
            else:
                assert outcome["usage"] == {
                    "input": 7,
                    "output": expected_output,
                    "cache_read": 0,
                    "cache_write": 0,
                }
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize(
    "kind",
    [
        "global",
        "request",
        "unavailable",
        "empty",
        "native-usage",
        "total-usage",
        "detailed-usage",
    ],
)
def test_outcome_fingerprint_and_uncached_input(kind, proxy_case, monkeypatch):
    import litellm
    from litellm.litellm_core_utils.redact_messages import (
        redact_message_input_output_from_logging,
    )
    from litellm.types.utils import Usage

    cb, wire, setup = proxy_case
    case = keyword_case(wire)
    normalized = Usage(
        prompt_tokens=15,
        completion_tokens=2,
        total_tokens=17,
        prompt_tokens_details={"cached_tokens": 5, "cache_write_tokens": 3},
    )
    if kind == "detailed-usage":
        normalized = Usage(
            prompt_tokens=16,
            completion_tokens=2,
            total_tokens=18,
            prompt_tokens_details={
                "text_tokens": 7,
                "cached_tokens": 5,
                "cache_write_tokens": 3,
            },
        )
    usage = (
        normalized.model_dump()
        if kind != "native-usage"
        else {
            "input_tokens": 7,
            "output_tokens": 2,
            "cache_read_input_tokens": 5,
            "cache_creation_input_tokens": 3,
        }
    )

    async def run():
        token = await setup(case)
        body = snapshot_hook_body(case["input"]["body"])
        try:
            routed = await cb.async_pre_call_hook(
                token, None, body, "anthropic_messages"
            )
            kwargs = {
                "litellm_params": {"litellm_metadata": routed["litellm_metadata"]},
                "standard_logging_object": {"metadata": {"usage_object": usage}},
            }
            monkeypatch.setattr(litellm, "turn_off_message_logging", kind == "global")
            if kind == "request":
                kwargs["standard_callback_dynamic_params"] = {
                    "turn_off_message_logging": True
                }
            response = (
                None
                if kind == "unavailable"
                else {
                    "content": []
                    if kind == "empty"
                    else [{"type": "text", "text": "fixture"}]
                }
            )
            response = redact_message_input_output_from_logging(kwargs, response)
            await cb.async_log_success_event(kwargs, response, None, None)
            await cb.drain()
            [(_, outcome)] = wire.events
            if kind in {"global", "request", "unavailable", "empty"}:
                assert outcome["output_fingerprint"] == (
                    hashlib.sha256(b"").hexdigest() if kind == "empty" else None
                )
            else:
                assert outcome["usage"] == {
                    "input": 7,
                    "output": 2,
                    "cache_read": 5,
                    "cache_write": 3,
                }
        finally:
            await cb.aclose()

    asyncio.run(run())
