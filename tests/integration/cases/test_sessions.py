import json
from uuid import uuid4

import pytest

from tests.integration.cases.http_client import body, send

ACTIVITIES = ("code", "debug", "explore", "plan", "review", "ops", "docs")


def routed(gateway, payload, session=None, child=None):
    status, headers, response = send(gateway.ingress, payload, session, child)
    assert status == 200
    decision = headers["x-router-decision"]
    assert decision
    planned = gateway.await_record(decision, "decision")
    outcome = gateway.await_record(decision, "outcome")
    assert outcome["kind"] == "success"
    return planned, outcome, json.loads(response)


@pytest.mark.parametrize("activity", ACTIVITIES)
def test_new_ask_for_each_activity(gateway, activity):
    gateway.classifier_script(
        {"route": "D", "activity": chr(65 + ACTIVITIES.index(activity)), "delay_ms": 0}
    )
    session = uuid4().hex
    decision, outcome, _ = routed(gateway, body(f"synthetic {activity} work"), session)
    assert decision["point"] == "new_ask"
    assert decision["rating"]["act"] == activity
    assert decision["selected"] == {"alias": "route-big", "effort": "high"}
    assert outcome["served"]["model_group"] == "route-big"
    assert gateway.classifier_counts() == {"route": 1, "activity": 1, "delivered": 2}
    (call,) = gateway.calls()
    assert call["path"] == "/B/v1/messages"
    assert call["body"]["model"] == "claude-opus-5-5"
    assert call["body"]["thinking"] == {"type": "adaptive"}
    assert call["body"]["output_config"] == {"effort": "high"}
    assert json.loads(gateway.state(session)["pin"])["m"] == "route-big"


@pytest.mark.parametrize("child", [None, "fixture-child"])
def test_long_tool_loop(gateway, child):
    session = uuid4().hex
    history = [{"role": "user", "content": "synthetic tool loop"}]
    tool = {
        "name": "Read",
        "description": "Read text",
        "input_schema": {"type": "object"},
    }
    for turn in range(7):
        tool_use = {
            "type": "tool_use",
            "id": f"toolu_fixture_{turn}",
            "name": "Read",
            "input": {},
        }
        gateway.script({"A": {"content": [tool_use], "stop_reason": "tool_use"}})
        decision, _, reply = routed(
            gateway, body(messages=history) | {"tools": [tool]}, session, child
        )
        (call,) = gateway.calls()
        assert call["path"] == "/A/v1/messages"
        assert call["body"]["messages"] == history
        if turn == 0:
            assert decision["point"] == ("spawn" if child else "new_ask")
        else:
            assert decision["point"] in {"continuation", "review"}
        history += [
            {"role": "assistant", "content": reply["content"]},
            {
                "role": "user",
                "content": [
                    {
                        "type": "tool_result",
                        "tool_use_id": tool_use["id"],
                        "content": "synthetic tool result",
                    },
                ],
            },
        ]
    assert gateway.classifier_counts()["route"] == 2  # opening rating and one review
    assert (
        json.loads(gateway.state(session, child or "main")["pin"])["m"] == "route-small"
    )
    if child:
        assert not gateway.state(session)


def test_no_scope_stays_in_default_domain(gateway):
    gateway.classifier_script({"route": "C", "activity": "A", "delay_ms": 0})
    decision, _, _ = routed(gateway, body())
    assert decision["primary_reason"] == "no_scope"
    (call,) = gateway.calls()
    assert call["path"] != "/C/v1/messages"
    assert gateway.classifier_counts()["route"] == 1


@pytest.mark.parametrize(
    ("model", "effort"), [("router/auto-cost", "low"), ("router/auto-quality", "high")]
)
def test_mode_alias_is_routed(gateway, model, effort):
    gateway.classifier_script({"route": "D", "activity": "A", "delay_ms": 0})
    session = uuid4().hex
    decision, _, _ = routed(gateway, body(model=model), session)
    assert decision["selected"] == {"alias": "route-big", "effort": effort}
    assert gateway.classifier_counts()["route"] == 1
    (call,) = gateway.calls()
    assert call["path"] == "/B/v1/messages"
    assert call["body"]["thinking"] == {"type": "adaptive"}
    assert call["body"]["output_config"] == {"effort": effort}


def test_explicit_pin_bypasses_classifier(gateway):
    session = uuid4().hex
    decision, outcome, _ = routed(gateway, body(model="router/pin-medium"), session)
    assert decision["primary_reason"] == "pin_model"
    assert decision["selected"] == {"alias": "route-other", "effort": "medium"}
    assert outcome["served"]["model_group"] == "route-other"
    (call,) = gateway.calls()
    assert call["path"] == "/C/v1/messages"
    assert call["body"]["model"] == "claude-sonnet-5-5"
    assert call["body"]["thinking"] == {"type": "adaptive"}
    assert call["body"]["output_config"] == {"effort": "medium"}
    assert gateway.classifier_counts()["route"] == 0


def test_cross_provider_new_ask_strips_foreign_thinking(gateway):
    session = uuid4().hex
    gateway.script({"A": {"thinking": "synthetic thinking"}})
    history = [{"role": "user", "content": "synthetic original ask"}]
    decision, _, answer = routed(gateway, body(messages=history), session)
    assert decision["selected"]["alias"] == "route-small"
    (first_call,) = gateway.calls()
    assert (first_call["path"], first_call["status"]) == ("/A/v1/messages", 200)
    assert answer["content"][0]["type"] == "thinking"
    history += [
        {"role": "assistant", "content": answer["content"]},
        {"role": "user", "content": "synthetic distinct follow-up"},
    ]
    gateway.script({})
    gateway.classifier_script({"route": "C", "activity": "A", "delay_ms": 0})
    decision, outcome, _ = routed(gateway, body(messages=history), session)
    assert decision["point"] == "new_ask"
    assert decision["rating"]["tier"] == "medium"
    assert decision["selected"] == {"alias": "route-other", "effort": "medium"}
    assert outcome["served"]["model_group"] == "route-other"
    (call,) = gateway.calls()
    assert (call["path"], call["status"]) == ("/C/v1/messages", 200)
    expected = history.copy()
    expected[1] = {"role": "assistant", "content": [answer["content"][1]]}
    assert call["body"]["messages"] == expected
    assert json.loads(gateway.state(session)["pin"])["m"] == "route-other"


def test_compaction_rewinds_lineage(gateway):
    session = uuid4().hex
    messages = [
        {"role": "user", "content": "synthetic initial ask"},
        {"role": "assistant", "content": "synthetic initial response"},
        {"role": "user", "content": "synthetic final ask before compaction"},
    ]
    routed(gateway, body(messages=messages), session)
    compacted = [
        {
            "role": "user",
            "content": "This session is being continued from a previous conversation. Synthetic summary.",
        }
    ]
    gateway.script({})
    decision, _, _ = routed(gateway, body(messages=compacted), session)
    assert decision["primary_reason"] == "lineage_reset"
    (call,) = gateway.calls()
    assert call["body"]["messages"] == compacted
