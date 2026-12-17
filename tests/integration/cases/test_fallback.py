import os
from uuid import uuid4

import pytest

from tests.integration.cases.http_client import body, send


@pytest.mark.parametrize("stream", [False, True])
@pytest.mark.parametrize("exhausted", [False, True])
def test_native_http_fallback(gateway, stream, exhausted):
    gateway.script({"A": {"status": 529}, "B": {"status": 500 if exhausted else 200}})
    session = uuid4().hex
    status, headers, response = send(
        gateway.ingress,
        body("nothink native fallback", stream=stream),
        session,
        proxy="litellm-1",  # Default-off stream control.
    )
    minimum = os.getenv("LITELLM_TEST_VERSION", "1.109.0") == "1.109.0"
    client_failure = (
        500 if minimum and not os.getenv("CONFORMANCE_LITELLM_MAIN") else 529
    )
    calls = gateway.calls()
    provider_attempts = [(call["path"], call["status"]) for call in calls]
    assert status == (client_failure if exhausted else 200), provider_attempts
    assert provider_attempts == [
        ("/A/v1/messages", 529),
        ("/B/v1/messages", 500 if exhausted else 200),
    ]
    for call in calls:
        assert call["body"]["messages"] == [
            {"role": "user", "content": "native fallback"}
        ]
    decision = gateway.await_scope_decision(session)["decision_id"]
    attempts = gateway.await_attempts(decision, 2 if exhausted else 1)
    assert [
        (r["model_group"], r["fallback_depth"], r["status"], r["error_class"])
        for r in attempts
    ] == [
        ("route-small", None, 500, "overload"),
        *([("route-big", 1, 500, "server")] if exhausted else []),
    ]
    if exhausted:
        outcome = gateway.await_record(decision, "outcome")
        assert (outcome["kind"], outcome["status"], outcome["error_class"]) == (
            "failure",
            500,
            "overload",
        )
        assert gateway.wait(
            lambda: gateway.stream_observations(decision).get(
                "outcome_enqueued:failure"
            )
        )
        assert "pin" not in gateway.state(session)
    else:
        assert headers["x-router-decision"] == decision
        assert "served B" in response
        if stream:
            assert gateway.await_stream(decision, billing=True) == {
                "iterator": "message_stop",
                "billing": True,
            }
            assert "pin" not in gateway.state(session)
        else:
            outcome = gateway.await_record(decision, "outcome")
            assert outcome["kind"] == "success"
            assert outcome["served"]["model_group"] == "route-big"
            assert gateway.wait(
                lambda: gateway.stream_observations(decision).get(
                    "outcome_enqueued:success"
                )
            )
            assert '"m":"route-big"' in gateway.state(session)["pin"]


@pytest.mark.parametrize("stream", [False, True])
def test_low_effort_parity_across_eligible_hops(gateway, stream):
    """Check the native wire: LiteLLM can translate identical catalog patches differently."""
    gateway.script({"A": {"status": 529}})
    request = body("nothink low effort", stream=stream)
    status, _, _ = send(gateway.ingress, request, uuid4().hex)
    assert status == 200
    primary, fallback = gateway.calls()
    assert [primary["path"], fallback["path"]] == ["/A/v1/messages", "/B/v1/messages"]
    for call in (primary, fallback):
        assert call["body"]["thinking"] == {"type": "adaptive"}
        assert call["body"]["output_config"] == {"effort": "low"}


def test_small_low_effort_reaches_native_provider(gateway):
    request = body("nothink low effort") | {"max_tokens": 4096}
    status, headers, _ = send(gateway.ingress, request, uuid4().hex)
    assert status == 200
    decision = gateway.await_record(headers["x-router-decision"], "decision")
    assert decision["selected"] == {"alias": "route-small", "effort": "low"}
    (call,) = gateway.calls()
    assert call["path"] == "/A/v1/messages"
    assert call["body"]["model"] == "synthetic-adaptive"
    assert call["body"]["thinking"] == {"type": "adaptive"}
    assert call["body"]["output_config"] == {"effort": "low"}


@pytest.mark.parametrize(
    "scenario", ["move", "fallback", "stream_fallback", "rejection", "adapter_error"]
)
def test_client_credentials_stay_on_claude_deployments(gateway, scenario):
    text = "nothink scoped credential request"
    request = body(text, stream=scenario == "stream_fallback")
    child = None
    expected = [("/A/v1/messages", False)]
    if scenario == "move":
        gateway.classifier_script({"route": "C", "activity": "A", "delay_ms": 0})
        request = body("synthetic credential move")
        expected = [("/C/v1/messages", False)]
    elif scenario in {"fallback", "stream_fallback"}:
        gateway.script({"A": {"status": 529}})
        expected = [("/A/v1/messages", True), ("/B/v1/messages", False)]
    elif scenario == "rejection":
        request["tags"] = ["g0-primary-pipeline"]
    else:
        child = "conformance-raise"

    session = uuid4().hex
    status, headers, _ = send(
        gateway.ingress, request, session, child, credentials=True
    )
    assert status == 200
    assert ("x-router-decision" in headers) == (
        scenario in {"move", "fallback", "stream_fallback"}
    )
    calls = gateway.calls()
    assert [(call["path"], call["client_oauth"]) for call in calls] == expected
    for call, (_, allowed) in zip(calls, expected, strict=True):
        assert call["oauth_beta"] == allowed
        if not allowed:
            assert not call["client_api_key"]
            assert call["deployment_api_key"]
