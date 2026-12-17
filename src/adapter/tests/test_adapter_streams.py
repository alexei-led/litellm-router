"""D73: a billing candidate and a clean native iterator must share one stamp."""

import asyncio
from copy import deepcopy
from dataclasses import replace
from hashlib import sha256

import pytest
from adapter_test_support import DECISION, close_proxy_callback, keyword_case

START = b'event: message_start\ndata: {"type":"message_start","message":{"model":"router/auto"}}\n\n'
DELTA = 'event: content_block_delta\ndata: {"type":"content_block_delta",\ndata: "delta":{"text":"café"}}\n\n'.encode()
STOP = b'event: message_stop\ndata: {"type":"message_stop"}\n\n'
ERROR = b'event: error\ndata: {"type":"error"}\n\n'
PING = b': keepalive\n\nevent: ping\ndata: {"type":"ping"}\n\n'
CLEAN = START + DELTA + STOP
SERVED = {
    "model_group": "route-big",
    "model_id": "deployment-b",
    "api_base": "http://fixture/B",
}


def request(cb):
    return cb._write_metadata(
        {"stream": True},
        {"receipt": "synthetic-receipt", "decision_id": DECISION},
        "router/auto",
        "test-attempt",
    )


@pytest.fixture
def stream(modules, monkeypatch):
    adapter, _ = modules
    config = adapter.AdapterConfig.from_mapping(
        {"key_file": "fixture", "stream_success_groups": ["route-big"]}
    )
    cb = adapter.RouterAdapter(config)
    outcomes = []
    monkeypatch.setattr(cb, "_enqueue_outcome", outcomes.append)
    return cb, request(cb), outcomes


async def bill(cb, data, *, redact=False, **overrides):
    await cb.async_log_success_event(
        {
            "litellm_params": deepcopy(data),
            "standard_logging_object": {
                **SERVED,
                "metadata": {"usage_object": {"input_tokens": 7, "output_tokens": 4}},
                "startTime": 1,
                "completionStartTime": 1.125,
                **overrides,
            },
            "standard_callback_dynamic_params": {"turn_off_message_logging": redact},
        },
        {"content": [{"type": "text", "text": "private response"}]},
        None,
        None,
    )


async def chunks(parts):
    for part in parts:
        yield part


async def iterate(cb, data, parts=(CLEAN,)):
    hook = cb.async_post_call_streaming_iterator_hook(None, chunks(parts), data)
    for part in parts:
        assert await anext(hook) is part
    with pytest.raises(StopAsyncIteration):
        await anext(hook)


@pytest.mark.parametrize("settings", [{}, {"stream_success_groups": []}])
def test_clean_stream_is_log_only_by_default(modules, monkeypatch, settings):
    adapter, _ = modules
    cb = adapter.RouterAdapter(
        adapter.AdapterConfig.from_mapping({"key_file": "fixture", **settings})
    )
    outcomes = []
    monkeypatch.setattr(cb, "_enqueue_outcome", outcomes.append)
    data = request(cb)

    async def run():
        await iterate(cb, data)
        await bill(cb, data)

    asyncio.run(run())
    assert cb.counters.get("stream_success_logged") == 1
    assert not outcomes


@pytest.mark.parametrize("billing_first", [False, True])
@pytest.mark.parametrize("redact", [False, True])
def test_confirm_once_only_after_normal_exhaustion(stream, billing_first, redact):
    cb, data, outcomes = stream
    # Split CRLF, UTF-8, JSON and the stop delimiter; also coalesce multiple frames.
    raw = CLEAN.replace(b"\n", b"\r\n")
    parts = [PING.decode(), *(raw[i : i + 1] for i in range(len(raw))), PING]

    async def run():
        await cb.async_post_call_response_headers_hook(data, None, object())
        if billing_first:
            await bill(cb, data, redact=redact)
            await bill(cb, data, model_id="duplicate")
            stamp = cb._internal_metadata(data["litellm_metadata"])
            assert "private response" not in repr(stamp.stream_candidate)
        hook = cb.async_post_call_streaming_iterator_hook(
            None, chunks(parts), deepcopy(data)
        )
        for part in parts:
            assert await anext(hook) is part
            assert not outcomes
        with pytest.raises(StopAsyncIteration):
            await anext(hook)
        if not billing_first:
            await iterate(cb, data)
            assert not outcomes
            await bill(cb, data, redact=redact)
        assert len(outcomes) == 1
        await bill(cb, data)
        await iterate(cb, data)

    asyncio.run(run())
    assert outcomes == [
        {
            "receipt": "synthetic-receipt",
            "kind": "success",
            "served": SERVED,
            "usage": {"input": 7, "output": 4, "cache_read": 0, "cache_write": 0},
            "ttft_ms": 125,
            "status": None,
            "error_class": None,
            "reject_check": None,
            "output_fingerprint": None
            if redact
            else sha256(b"private response").hexdigest(),
        }
    ]


@pytest.mark.parametrize(
    "parts",
    [
        [],
        [START],
        [STOP],
        [STOP, START, STOP],
        [DELTA, CLEAN],
        [START, CLEAN],
        [CLEAN, STOP],
        [CLEAN, DELTA],
        [CLEAN, START],
        [CLEAN, b"partial"],
        [ERROR, CLEAN],
        [START, ERROR, DELTA, STOP],
        [START, DELTA, ERROR, STOP],
        [CLEAN, ERROR],
        [CLEAN[:-1]],
        [CLEAN[:-2]],
        [CLEAN, b"\xff\n\n"],
        [START, b'event: message_stop\ndata: {"type":"error"}\n\n'],
        [
            START,
            b'event: error\nevent: message_stop\ndata: {"type":"message_stop"}\n\n',
        ],
        [
            START,
            b'event: message_stop\ndata: {"type":"error","type":"message_stop"}\n\n',
        ],
        [START, b'event: message_stop\ndata: {"type":"message_stop","x":NaN}\n\n'],
        [START, b"event: message_stop\ndata: []\n\n"],
        [START, b'data: {"type":"message_stop"}\n\n'],
        [START, b"event: message_stop\n\n"],
        [START, b"event: message_stop\ndata: {\n\n"],
        [START, b"garbage\n\n", STOP],
        [START, object(), STOP],
    ],
)
def test_invalid_iterator_cannot_be_repaired_by_duplicate_callbacks(stream, parts):
    cb, data, outcomes = stream

    async def run():
        await bill(cb, data)
        await iterate(cb, data, parts)
        await iterate(cb, data)
        await bill(cb, data)

    asyncio.run(run())
    assert not outcomes


def test_frame_bound_is_per_event_and_cumulative_across_chunks(stream, modules):
    cb, data, outcomes = stream
    limit = modules[0]._NativeStream.FRAME_LIMIT
    comment = b":" + b"x" * (limit - 3) + b"\n\n"

    async def run():
        await iterate(cb, data, [START, comment[:-2], b"x\n\n", STOP])
        await bill(cb, data)
        assert not outcomes
        valid = request(cb)
        await iterate(cb, valid, [START + comment * 2 + STOP])
        await bill(cb, valid)

    asyncio.run(run())
    assert len(outcomes) == 1


@pytest.mark.parametrize("reason", ["disconnect", "failure", "cancellation"])
def test_abandoned_iterator_after_stop_never_confirms(stream, reason):
    cb, data, outcomes = stream

    async def source():
        yield CLEAN
        if reason == "failure":
            raise ConnectionError
        await asyncio.Future()

    async def run():
        await bill(cb, data)
        hook = cb.async_post_call_streaming_iterator_hook(None, source(), data)
        assert await anext(hook) == CLEAN
        if reason == "disconnect":
            await hook.aclose()
        elif reason == "failure":
            with pytest.raises(ConnectionError):
                await anext(hook)
        else:
            task = asyncio.create_task(anext(hook))
            await asyncio.sleep(0)
            task.cancel()
            with pytest.raises(asyncio.CancelledError):
                await task
        await bill(cb, data)

    asyncio.run(run())
    assert not outcomes


@pytest.mark.parametrize(
    "fields",
    [
        {"model_group": "route-small"},
        {"model_group": "router/auto"},
        {"model_group": ""},
        {"model_id": None},
        {"model_id": " "},
        {"api_base": ""},
        {"api_base": 1},
    ],
)
def test_stream_requires_listed_served_identity(stream, fields):
    cb, data, outcomes = stream

    async def run():
        await iterate(cb, data)
        await bill(cb, data, **fields)

    asyncio.run(run())
    assert not outcomes


@pytest.mark.parametrize(
    "untrusted", [None, {"receipt": "synthetic-receipt", "decision_id": DECISION}]
)
def test_same_ids_are_not_the_same_stamp(stream, modules, untrusted):
    cb, data, outcomes = stream
    other = request(cb)
    forged = {"litellm_metadata": {modules[0].INTERNAL_KEY: untrusted}}

    async def run():
        await iterate(cb, data)
        await bill(cb, other)
        await bill(cb, forged)
        await iterate(cb, forged)
        assert not outcomes
        await bill(cb, data)
        await iterate(cb, other)

    asyncio.run(run())
    assert len(outcomes) == 2


def test_stream_replacement_and_already_terminal_attempt_cannot_confirm(stream):
    from litellm.exceptions import ModifyResponseException

    cb, data, outcomes = stream

    async def run():
        await bill(cb, data)
        await cb.async_post_call_failure_hook(
            data,
            ModifyResponseException("replacement", "route-big", data, "fixture"),
            None,
        )
        await iterate(cb, data)
        other = request(cb)
        await bill(cb, other)
        cb._internal_metadata(other["litellm_metadata"]).terminal = True
        await iterate(cb, other)

    asyncio.run(run())
    assert not outcomes


def test_native_stream_fallback_wire_identity(
    modules, proxy_case, proxy_loop, monkeypatch
):
    """Check the signed payload, including the API base omitted from outcome records."""
    import httpx

    _, proxy = modules
    cb, wire, setup = proxy_case
    case = keyword_case(wire)
    wire.reply["fallbacks"] = [{"model": "route-big"}]
    wire.status["route-small"] = 529
    wire.stream_provider = True
    monkeypatch.setattr(
        cb, "_config", replace(cb.config, stream_success_groups=("route-big",))
    )

    async def run():
        await setup(case, deployment_info={"route-big": {"id": "deployment-b"}})
        try:
            async with httpx.AsyncClient(
                transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
            ) as client:
                response = await client.post(
                    "/v1/messages", json={**case["input"]["body"], "stream": True}
                )
            assert (
                response.status_code == 200 and "event: message_stop" in response.text
            )
            assert [group for group, _ in wire.provider] == ["route-small", "route-big"]
            await wire.wait_for_events(2)
            await cb.drain()
            (attempt_path, attempt), (outcome_path, outcome) = wire.events
            assert (attempt_path, attempt["error_class"]) == ("/v1/attempt", "overload")
            assert (outcome_path, outcome["kind"]) == ("/v1/outcome", "success")
            assert outcome["receipt"] == attempt["receipt"] == wire.last_receipt
            assert outcome["served"] == {
                "model_group": "route-big",
                "model_id": "deployment-b",
                # Native transformation.py:349 (v1.109.0), :375 (v1.113.4).
                "api_base": cb.config.service_url + "/route-big/v1/messages",
            }
            assert outcome["usage"] == {
                "input": 4,
                "output": 2,
                "cache_read": 0,
                "cache_write": 0,
            }
        finally:
            await close_proxy_callback(cb)

    proxy_loop.run(run())
