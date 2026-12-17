import json
from contextlib import nullcontext
from uuid import uuid4

import pytest

from tests.integration.cases.http_client import BYPASS_INPUTS, body, open_reply, send


def test_compatibility_replays_defaults_and_keeps_guardrail_order(gateway):
    status, headers, _ = send(
        gateway.ingress,
        body("nothink fixture compatibility"),
        uuid4().hex,
        child="conformance-compatibility",
    )
    assert status == 200
    assert headers["x-router-decision"]
    (call,) = gateway.calls()
    assert call["path"] == "/A/v1/messages"
    prefix = "conformance compatibility "
    seen = [
        line.removeprefix(prefix)
        for line in gateway.logs("litellm-1", "litellm-2").splitlines()
        if line.startswith(prefix)
    ]
    assert seen == [
        "rewrite True",
        "fixture-sequential",
        "fixture-parallel",
        "defaults True",
    ]


def test_keyword_history_and_settlement(gateway):
    session = uuid4().hex
    gateway.script(
        {
            "A": {
                "usage": {
                    "cache_creation_input_tokens": 5,
                    "cache_read_input_tokens": 7,
                }
            }
        }
    )
    status, headers, response = send(
        gateway.ingress, body("nothink fixture ask"), session
    )
    assert status == 200
    assert "served A" in response
    decision = headers["x-router-decision"]
    assert decision
    (call,) = gateway.calls()
    assert call["path"] == "/A/v1/messages"
    assert call["body"]["messages"] == [{"role": "user", "content": "fixture ask"}]
    assert gateway.await_record(decision, "decision")["selected"] == {
        "alias": "route-small",
        "effort": "low",
    }
    outcome = gateway.await_record(decision, "outcome")
    assert outcome["kind"] == "success"
    assert outcome["usage"] == {
        "input": 10,
        "output": 4,
        "cache_write": 5,
        "cache_read": 7,
    }
    assert json.loads(gateway.state(session)["pin"])["m"] == "route-small"


def read_event(reply, expected):
    # The synthetic provider emits one JSON data line per SSE event (E11).
    assert reply.readline() == f"event: {expected}\n".encode()
    line = reply.readline()
    assert line.startswith(b"data: ")
    data = json.loads(line[6:])
    assert data["type"] == expected
    assert reply.readline() == b"\n"
    return data


def assert_unsettled(gateway, session, attempt, observed, primary="route-small"):
    assert not any(event.startswith("outcome_enqueued:") for event in observed)
    state = gateway.state(session)
    assert "pin" not in state  # The conformance catalog uses Table, not Auto.
    assert "ok" not in json.loads(state.get("lease", "{}"))
    pending = json.loads(state["pend"])[attempt]
    assert pending["m"] == primary and pending["seq"] > 0


@pytest.mark.parametrize("enabled", [False, True])
@pytest.mark.parametrize("leg", ["A", "B"])
@pytest.mark.parametrize("mode", ["clean", "error", "disconnect"])
def test_native_stream_terminal(gateway, mode, leg, enabled):
    script = {leg: {"sse_error": mode == "error", "gate": "terminal"}}
    expected_calls = [(f"/{leg}/v1/messages", 200)]
    if leg == "B":
        script["A"] = {"status": 529}
        expected_calls.insert(0, ("/A/v1/messages", 529))
    gateway.script(script)
    session = uuid4().hex
    payload = body("nothink fixture stream", stream=True)
    proxy = "litellm-2" if enabled else "litellm-1"
    with open_reply(gateway.ingress, payload, session, proxy=proxy) as reply:
        assert reply.headers["x-fixture-proxy"] == proxy
        assert reply.status == 200
        assert reply.headers.get_content_type() == "text/event-stream"
        decision = reply.headers["x-router-decision"]
        start = read_event(reply, "message_start")
        assert start["message"]["model"] == payload["model"]
        read_event(reply, "content_block_start")
        delta = read_event(reply, "content_block_delta")
        assert delta["delta"]["text"] == f"served {leg}"
        # The delta marks progress beyond the headers hook. The provider still
        # holds the terminal event, even after a recovered HTTP failure.
        attempt = gateway.await_record(decision, "decision")["attempt_id"]
        if leg == "B":
            (hop,) = gateway.await_attempts(decision, 1)
            assert hop["attempt_id"] == attempt
            assert hop["model_group"] == "route-small"
            assert hop["error_class"] == "overload"
        early = gateway.stream_observations(decision)
        assert "iterator" not in early
        assert_unsettled(gateway, session, attempt, early)
        if mode != "disconnect":
            read_event(reply, "content_block_stop")
            gateway.release()
            if mode == "clean":
                read_event(reply, "message_delta")
                read_event(reply, "message_stop")
            else:
                error = read_event(reply, "error")
                assert error["error"]["type"] == "overloaded_error"
            assert reply.read().strip() == b""

    # Billing follows the real adapter callback. Wait for both markers, in
    # either order, before ruling out even an enqueue lost before delivery.
    observed = gateway.await_stream(decision, billing=True)
    if mode == "disconnect":
        gateway.release()
    print(f"terminal probe {leg} {mode}: {observed}")
    expected = {"clean": "message_stop", "error": "error", "disconnect": None}
    if enabled and mode == "clean":
        assert observed == {
            "iterator": "message_stop",
            "billing": True,
            "outcome_enqueued:success": True,
        }
        outcome = gateway.await_record(decision, "outcome")
        group = "route-small" if leg == "A" else "route-big"
        assert outcome["kind"] == "success" and outcome["attempt_id"] == attempt
        assert outcome["served"] == {"model_group": group, "model_id": group}
        assert outcome["usage"] == {
            "input": 10,
            "output": 4,
            "cache_read": 2,
            "cache_write": 3,
        }
        state = gateway.state(session)
        assert json.loads(state["pin"])["m"] == group
        assert attempt not in json.loads(state.get("pend", "{}"))
    else:
        assert_unsettled(gateway, session, attempt, observed)
        assert observed == {"iterator": expected[mode], "billing": True}
    assert [(c["path"], c["status"]) for c in gateway.calls()] == expected_calls


@pytest.mark.parametrize("fault", ["malformed", "truncated", "repeated"])
def test_native_stream_invalid_stop(gateway, fault):
    gateway.script({"A": {"stop_fault": fault}})
    session = uuid4().hex
    status, headers, response = send(
        gateway.ingress,
        body("nothink invalid stop", stream=True),
        session,
        proxy="litellm-2",
    )
    assert status == 200 and "served A" in response
    stop = 'event: message_stop\ndata: {"type":"message_stop"}\n\n'
    assert (
        response[response.index("event: message_stop") :]
        == {
            "malformed": stop.replace('"message_stop"', '"message_delta"'),
            "truncated": stop[:-1],
            "repeated": stop + stop,
        }[fault]
    )
    decision = headers["x-router-decision"]
    attempt = gateway.await_record(decision, "decision")["attempt_id"]
    observed = gateway.await_stream(decision, billing=True)
    assert observed == {"iterator": "message_stop", "billing": True}
    assert_unsettled(gateway, session, attempt, observed)


def test_native_stream_unlisted_group(gateway):
    gateway.classifier_script({"route": "C", "activity": "A", "delay_ms": 0})
    session = uuid4().hex
    status, headers, response = send(
        gateway.ingress,
        body("synthetic unlisted group", stream=True),
        session,
        proxy="litellm-2",
    )
    assert status == 200 and "served C" in response
    decision = headers["x-router-decision"]
    attempt = gateway.await_record(decision, "decision")["attempt_id"]
    observed = gateway.await_stream(decision, billing=True)
    assert observed == {"iterator": "message_stop", "billing": True}
    assert_unsettled(gateway, session, attempt, observed, primary="route-other")


def test_native_stream_duplicate_billing(gateway):
    status, headers, response = send(
        gateway.ingress,
        body("nothink duplicate billing", stream=True),
        uuid4().hex,
        "conformance-duplicate",
        proxy="litellm-2",
    )
    assert status == 200 and "served A" in response
    decision = headers["x-router-decision"]
    assert gateway.await_stream(decision, billing=True) == {
        "iterator": "message_stop",
        "duplicate": True,
        "billing": True,
        "outcome_enqueued:success": True,
    }
    assert gateway.await_record(decision, "outcome")["kind"] == "success"


@pytest.mark.parametrize(
    "fault",
    ["service_down", "service_slow", "redis_down", "bad_request", "adapter_raises"],
)
def test_alias_passthrough(gateway, controls, fault):
    control, expected_status, expected_text = controls[fault == "bad_request"]
    counters = gateway.counters()
    gateway.script({"A": {"status": 400}} if fault == "bad_request" else {})
    session = uuid4().hex
    fault_context = (
        nullcontext()
        if fault == "adapter_raises"
        else gateway.fault(
            "service_down" if fault == "bad_request" else fault,
        )
    )
    child = "conformance-raise" if fault == "adapter_raises" else "main"
    with fault_context:
        status, headers, response = send(gateway.ingress, body(), session, child)
        assert status == expected_status
        if fault == "bad_request":
            assert response == expected_text
        assert (
            "synthetic invalid request" if fault == "bad_request" else "served A"
        ) in response
        assert "x-router-decision" not in headers
        after = gateway.counters()
        assert (
            after.get("unverified_alias_passthrough", 0)
            == counters.get("unverified_alias_passthrough", 0) + 1
        )
        fault_counter = {
            "service_slow": "route_timeout",
            "adapter_raises": "hook_error",
        }.get(fault, "route_error")
        assert after.get(fault_counter, 0) == counters.get(fault_counter, 0) + 1
        (served,) = gateway.calls()
        assert served["path"] == control["path"] == "/A/v1/messages"
        assert served["body"] == control["body"]
    assert not gateway.state(session, child)


@pytest.mark.parametrize("path", BYPASS_INPUTS)
def test_other_protocol_bypasses_adapter(gateway, controls, path):
    before = {r["decision_id"] for r in gateway.records() if r["type"] == "decision"}
    counters = gateway.passthroughs()
    session = uuid4().hex
    status, headers, _ = send(gateway.ingress, BYPASS_INPUTS[path], session, path=path)
    assert status == 200
    assert "x-router-decision" not in headers
    assert gateway.calls() == [controls[path]]
    assert {
        r["decision_id"] for r in gateway.records() if r["type"] == "decision"
    } == before
    assert gateway.passthroughs() == counters
    assert not gateway.state(session)
