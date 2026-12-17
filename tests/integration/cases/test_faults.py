import json
from concurrent.futures import ThreadPoolExecutor
from contextlib import nullcontext
from time import monotonic
from uuid import uuid4

import pytest

from tests.integration.cases.http_client import BYPASS_INPUTS, body, send


@pytest.mark.parametrize("fault", ["classifier_down", "classifier_slow"])
def test_classifier_fault_keeps_alias_body(gateway, controls, fault):
    session = uuid4().hex
    control, _, _ = controls[False]
    if fault == "classifier_slow":
        gateway.classifier_script({"route": "D", "activity": "A", "gate": True})
    counters = gateway.passthroughs()
    with gateway.fault(fault) if fault == "classifier_down" else nullcontext():
        started = monotonic()
        status, headers, response = send(gateway.ingress, body(), session)
    assert status == 200
    if fault == "classifier_slow":
        # Read the pin before unblocking the reply, without waiting for records.
        pin = gateway.state(session).get("pin")
        gateway.release_classifier(headers)
        elapsed = monotonic() - started
        print(f"late classifier send-to-release: {elapsed:.3f}s")

        def late_tier():
            state = gateway.state(session)
            if json.loads(state.get("rate", "{}")).get("tier") == "high":
                return state

        try:
            rated = gateway.wait(late_tier)
        except AssertionError as exc:
            exc.add_note(
                f"Late tier was not observed: send-to-release took {elapsed:.3f}s "
                "against the fixture's 4.500s classifier lease."
            )
            raise
        assert rated.get("pin") == pin
        assert gateway.classifier_counts()["route"] == 1

    assert "served A" in response
    assert gateway.calls() == [control]
    decision = gateway.await_record(headers["x-router-decision"], "decision")
    assert decision["primary_reason"] == "classifier_unavailable"
    assert decision["rating"] is None
    assert decision["classifier"]["outcome"] in {"deadline", "error", "timeout"}
    # A verified no-change decision is not an adapter transport error (§9).
    assert gateway.passthroughs() == counters
    gateway.await_record(decision["decision_id"], "outcome")


def test_denied_alias_never_calls_provider(gateway):
    session = uuid4().hex
    status, headers, _ = send(gateway.ingress, body(model="router/pin-high"), session)
    assert status == 403
    assert "x-router-decision" not in headers
    assert not gateway.calls()
    assert not gateway.state(session)
    assert gateway.classifier_counts()["route"] == 0


@pytest.mark.parametrize("stream", [False, True])
def test_replacement_does_not_emit_upstream_failure(gateway, stream):
    session, child = uuid4().hex, "conformance-replacement"
    status, _, response = send(
        gateway.ingress,
        body("nothink synthetic replacement", stream=stream),
        session,
        child,
        proxy="litellm-2",
    )
    assert status == 200
    assert "synthetic guardrail replacement" in response
    assert not gateway.calls()
    decision = gateway.await_scope_decision(session, child)["decision_id"]

    # The replacement marker follows the adapter's failure hook. A failure
    # enqueue would already be visible, without waiting on the router writer.
    def replacement_seen():
        events = gateway.stream_observations(decision)
        if events.get("replacement_hook"):
            return events

    observed = gateway.wait(replacement_seen)
    assert observed["replacement_hook"] is True
    assert "outcome_enqueued:failure" not in observed
    assert "outcome_enqueued:success" not in observed
    assert "pin" not in gateway.state(session, child)


def test_lost_outcome_leaves_pending_without_pin(gateway):
    session = uuid4().hex
    gateway.script({"A": {"gate": "reply"}})
    before = gateway.counters().get("event_send_failure", 0)
    with ThreadPoolExecutor(max_workers=1) as executor:
        pending = executor.submit(
            send, gateway.ingress, body("nothink lose outcome"), session
        )
        (call,) = gateway.await_calls()
        assert call["path"] == "/A/v1/messages"
        with gateway.fault("service_down"):
            gateway.release()
            status, headers, response = pending.result(timeout=10)
            assert status == 200
            assert "served A" in response
            decision = headers["x-router-decision"]

            # Turn the asynchronous send into an observable completion before
            # restoring the router. Both replicas are used by the ingress.
            def delivered_failure():
                path = "/v1/chat/completions"
                for _ in range(2):
                    assert (
                        send(gateway.ingress, BYPASS_INPUTS[path], path=path)[0] == 200
                    )
                return gateway.counters().get("event_send_failure", 0) > before

            gateway.wait(delivered_failure)
    state = gateway.state(session)
    assert "pend" in state and "pin" not in state
    assert not any(
        r["type"] == "outcome" and r["decision_id"] == decision
        for r in gateway.records()
    )
