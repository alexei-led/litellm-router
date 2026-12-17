"""Offline controls for the harness itself, separate from the Compose pytest fixtures."""

import asyncio
import json
import signal
import subprocess
from contextlib import nullcontext
from decimal import Decimal
from types import SimpleNamespace
from uuid import uuid4

import pytest

from . import evidence as evidence_module
from . import run as driver
from .evidence import (
    Evidence,
    Failed,
    History,
    check_budget,
    check_post,
    check_scope,
    join,
    report,
)
from .observe import (
    Terminal,
    conflicting,
    message_roles,
    observe_projection,
    observe_send,
    posts,
    roles,
    shape,
    tool_hash,
)
from .run import (
    check_agent,
    check_compaction,
    check_cross,
    check_stream,
    check_tools,
    compact_tools,
    launch,
    main,
    trailing_system_after_user,
)
from .scenarios import EXPLORE


def test_projection_roles():
    raw = [
        {"role": "user"},
        {"role": {"text": "private-sentinel"}},
        {"role": "private-sentinel"},
    ]
    recorded = message_roles(raw)
    assert recorded == ["user", "invalid", "invalid"]
    assert "private-sentinel" not in json.dumps(recorded)
    for values, expected in (
        (["user", "system"], True),
        (["user", "system", "system"], True),
        (["assistant", "system"], False),
        (["user"], False),
        ([], False),
    ):
        assert trailing_system_after_user(values) == expected
    row = {}
    token = roles.set(row)
    try:
        project = observe_projection(lambda body: body)
        body = {"messages": [{"role": "user"}, {"role": "system"}]}
        assert project(body) == body
        assert row["projected_roles"] == ["user", "system"]
    finally:
        roles.reset(token)

    call = {"status": 200, "paired": True, "valid_thinking": True}
    probe = {
        "status": 200,
        "decision_id": "one",
        "posts": [call],
        "stopped": True,
        "ingress_roles": ["user", "system"],
        "projected_roles": ["user", "system"],
    }
    check_post(probe)
    with pytest.raises(Failed):
        check_post(probe | {"projected_roles": ["user"]})


@pytest.mark.parametrize(
    ("fault", "diagnostic"),
    [
        ("gateway", "gateway HTTP failure"),
        ("stream", "missing message_stop"),
        ("missing-post", "missing native post"),
        ("two-posts", "upstream retry"),
        ("unpaired-tool", "unpaired or failed provider tool result"),
        ("provider", "provider HTTP failure"),
    ],
)
def test_hidden_failure(fault, diagnostic):
    call = {"status": 200, "paired": True, "valid_thinking": True}
    probe = {"status": 200, "decision_id": "one", "posts": [call], "stopped": True}
    faults = {
        "gateway": {"status": 500},
        "stream": {"stopped": False},
        "missing-post": {"posts": []},
        "two-posts": {"posts": [call | {"status": 400}, call]},
        "unpaired-tool": {"posts": [call | {"paired": False}]},
        "provider": {"posts": [call | {"status": 429}]},
    }
    check_post(probe)
    with pytest.raises(Failed, match=diagnostic):
        check_post(probe | faults[fault])


def test_connection_retry():
    request = SimpleNamespace(
        method="POST",
        url=SimpleNamespace(path="/v1/messages"),
        content=b'{"messages":[]}',
    )

    async def exchange(retry):
        calls = []
        token = posts.set((b"s", calls))
        try:

            async def upstream(_client, _request):
                if retry and len(calls) == 1:
                    raise ConnectionError
                return SimpleNamespace(status_code=200)

            send = observe_send(upstream)
            try:
                await send(None, request)
            except ConnectionError:
                await send(None, request)
            check_post(dict(status=200, posts=calls, decision_id="one", stopped=True))
        finally:
            posts.reset(token)

    asyncio.run(exchange(False))
    with pytest.raises(Failed, match="retry"):
        asyncio.run(exchange(True))


def test_stream_and_session_headers():
    stream = Terminal()
    stream.feed(b'event: message_stop\ndata: {"type":"message_')
    assert not stream.stop
    stream.feed(b'stop"}\r\n')
    assert not stream.stop
    stream.feed(b"\r\n")
    assert stream.stop and (not stream.error)
    stream.feed(b'data: {"type":"error"}\n')
    assert stream.error
    for key in (
        b"x-litellm-session-id",
        b"x-litellm-trace-id",
        b"x-client-session-id",
    ):
        assert not conflicting([(key, b"s")], b"s")
        assert conflicting([(key, b"other")], b"s")


def test_redacted_thinking_and_tool_pairing():
    use = {"type": "tool_use", "id": "sensitive", "name": "Read"}
    result = {"type": "tool_result", "tool_use_id": "sensitive"}
    assistant = {
        "role": "assistant",
        "content": [{"type": "redacted_thinking", "data": "sensitive"}, use],
    }
    user = {"role": "user", "content": [result]}
    post = shape([assistant, user], b"s")
    assert post["paired"]
    system = {"role": "system", "content": [{"type": "text"}]}
    assert shape([assistant, user, system], b"s")["results"] == post["tools"]
    assert not shape(
        [assistant, user, dict(role="user", content="next"), system], b"s"
    )["results"]
    assert post["thinking"] == [0]
    assert "sensitive" not in json.dumps(post)
    assert post["tools"] != shape([assistant, user], b"t")["tools"]
    for messages in (
        [user, assistant],
        [assistant],
        [assistant, user, user],
        [assistant, user, assistant, user],
        [assistant, dict(user, content=[dict(result, is_error=True)])],
    ):
        assert not shape(messages, b"s")["paired"]
    decision = dict(scope_hash="scope", primary_reason="new_ask", secondary_reasons={})
    decision["point"] = "new_ask"
    history = History(("one", "a"))
    history.check(decision, post, "one", "a")
    with pytest.raises(Failed):
        history.check(decision, post, "two", "b")
    with pytest.raises(Failed):
        history.check(decision | {"primary_reason": "lineage_reset"}, post, "one", "a")


def test_thinking_requires_assistant_role():
    assistant = dict(role="assistant", content=[])
    history = [assistant, dict(role="user", content="next")]
    probe = dict(status=200, decision_id="one", stopped=True)
    for kind in ("thinking", "redacted_thinking"):
        block = dict(type=kind)
        good = shape([dict(assistant, content=[block]), history[-1]], b"s")
        check_post(dict(probe, posts=[dict(good, status=200)]))
        for role in ("user", "system"):
            bad = shape([*history, dict(role=role, content=[block])], b"s")
            assert not bad["thinking"]
            with pytest.raises(Failed, match="thinking outside assistant"):
                check_post(dict(probe, posts=[dict(bad, status=200)]))


def test_fixture_observes_destination_and_content():
    use = dict(type="tool_use", id="one", name="Read", input={"file_path": "cart.py"})
    result = dict(type="tool_result", tool_use_id="one", content="synthetic result")

    async def observed(leg, call, reply, *, fixture=True, host="fake-provider"):
        payload = {
            "messages": [
                dict(role="assistant", content=[call]),
                dict(role="user", content=[reply]),
            ]
        }
        request = SimpleNamespace(
            method="POST",
            url=SimpleNamespace(
                scheme="http", host=host, port=8000, path=f"/{leg}/v1/messages"
            ),
            content=json.dumps(payload).encode(),
        )
        calls = []
        token = posts.set((b"s", calls))
        try:

            async def upstream(_client, _request):
                return SimpleNamespace(status_code=200)

            send = observe_send(upstream, fixture=fixture)
            await send(None, request)
        finally:
            posts.reset(token)
        return calls[0]

    history = History()
    first = asyncio.run(observed("A", use, result))
    history.check_fixture(first, "route-small")
    history.check_fixture(asyncio.run(observed("C", use, result)), "route-other")
    history.check_fixture(asyncio.run(observed("B", use, result)), "route-big")
    for wrong in (first, asyncio.run(observed("C", use, result, host="other"))):
        with pytest.raises(Failed, match="wrong fake provider destination"):
            history.check_fixture(wrong, "route-other")
    for call, reply in (
        (dict(use, input={}), result),
        (use, dict(result, content="")),
    ):
        with pytest.raises(Failed, match="changed fixture tool content"):
            history.check_fixture(
                asyncio.run(observed("C", call, reply)), "route-other"
            )
    assert "synthetic result" not in json.dumps(first)
    live = asyncio.run(observed("A", use, result, fixture=False))
    assert "contents" not in live
    assert "leg" not in live


def test_compaction_allows_only_ordered_existing_pairs():
    def step(*ids):
        return ("one", {}, dict(tools=list(ids)))

    before = ("a", "b", "c")
    assert compact_tools([step(*before), step("a", "c")], before) == ("a", "c")
    assert compact_tools([step()], before) == ()
    for bad in (step("a", "replacement"), step("c", "a"), step("a", "a")):
        with pytest.raises(Failed, match="changed tool history at compaction"):
            compact_tools([bad, step()], before)


def test_anchored_loop_and_new_asks():
    ask = dict(
        scope_hash="s",
        point="new_ask",
        primary_reason="new_ask",
        secondary_reasons={},
    )
    continuation = ask | dict(point="continuation")
    first = dict(results=[], tools=[], assistants=0, thinking=[])
    loop = dict(results=[], tools=["x"], assistants=1, thinking=[])
    history = History()
    history.check(ask, first, "one", "a")
    history.check(continuation, loop, "one", "a")
    for route in [("one", "b"), ("two", "a"), ("two", "b")]:
        with pytest.raises(Failed):
            history.check(continuation, loop, *route)
    with pytest.raises(Failed, match="open loop"):
        history.check(ask, loop | dict(results=["x"]), "two", "b")
    history.check(ask, loop, "two", "b")
    with pytest.raises(Failed, match="thinking"):
        history.check(ask, loop | dict(thinking=[0], assistants=2), "one", "a")
    start = [
        ("one", ask, first),
        ("one", continuation, loop | dict(thinking=[0], results=["x"])),
    ]
    move = [("two", ask, loop)]
    back = [("one", ask, loop)]
    check_cross([start, move, back], True)
    carry = check_tools(start, (), {"x"})
    with pytest.raises(Failed, match="CLI and provider"):
        check_tools(start, (), {"other"})
    more = [
        *move,
        ("two", continuation, loop | dict(tools=["x", "y"], results=["y"])),
    ]
    carry = check_tools(more, carry, {"y"})
    check_tools([("one", ask, loop | dict(tools=["x", "y"]))], carry, set())
    for ids in (["x"], ["y", "x"]):
        with pytest.raises(Failed, match="lost or changed"):
            check_tools([("one", ask, loop | dict(tools=ids))], carry, set())
    for point in ("review", "escalation"):
        scheduled = [
            start[0],
            ("one", dict(continuation, point=point), start[1][2]),
        ]
        check_cross([scheduled, move, back], True)
    check_compaction(
        [start, [("one", ask | dict(primary_reason="lineage_reset"), first)]]
    )
    for wrong in (
        ask,
        ask | dict(scope_hash="other", primary_reason="lineage_reset"),
    ):
        with pytest.raises(Failed):
            check_compaction(
                [
                    start,
                    [
                        ("one", wrong, first),
                        (
                            "one",
                            continuation | dict(primary_reason="lineage_reset"),
                            loop,
                        ),
                    ],
                ]
            )
    for steps in (
        [start, move, move],
        [start, back, move],
        [start, [("two", ask | dict(scope_hash="other"), loop)], back],
    ):
        with pytest.raises(Failed):
            check_cross(steps, True)


def test_agent_scope_and_cli_parent():
    empty = dict(tools=[], results=[])
    ask = dict(scope_hash="parent", point="new_ask")
    start = ("one", ask, empty)
    spawn = ("two", dict(scope_hash="child", point="spawn"), empty)
    result = (
        "one",
        dict(ask, point="continuation"),
        dict(tools=["a"], results=["a"]),
    )
    tools = {"": {"a"}, "a": set()}
    check_agent([start, spawn, result], tools, "parent")
    for step in (
        [spawn, spawn, spawn],
        [start, result],
        [start, result, spawn],
        [start, ("two", dict(ask, point="spawn"), empty), result],
    ):
        with pytest.raises(Failed):
            check_agent(step, tools, "parent")
    for wrong in (
        {"": {"b"}, "b": set()},
        {"": {"a"}, "b": set()},
        {"": {"a"}, "a": {"missing"}},
    ):
        with pytest.raises(Failed):
            check_agent([start, spawn, result], wrong, "parent")


def test_wait_for_queued_failure(monkeypatch):
    responses = ["e2e observer ready"]
    monkeypatch.setattr(evidence_module, "docker", lambda *_: responses.pop(0))
    evidence = Evidence("test", False, Decimal("5"))
    session = evidence.session()
    digest = next(iter(evidence.sessions))
    probe = dict(
        session=digest,
        decision_id="old",
        watermark=2,
        stopped=True,
        status=200,
        posts=[dict(status=200, paired=True, valid_thinking=True)],
    )
    lines = f"e2e start {digest}\ne2e " + json.dumps(probe)
    record = json.dumps(dict(type="decision", decision_id="old", attempt_id="a"))
    spend = json.dumps(
        dict(
            request_id="r1",
            session=str(session),
            decision_id="old",
            attempt_id="a",
            status="success",
            cost="1",
        )
    )
    responses = [lines, record]
    assert not evidence.snapshot()
    responses = [
        lines + "\n" + lines.replace('"old"', '"new"'),
        record + "\n" + record.replace('"old"', '"new"'),
        spend + "\n" + spend.replace('"old"', '"new"').replace("r1", "r2"),
    ]
    with pytest.raises(Failed, match="unexpected or missing"):
        evidence.collect(session, 1)
    for kind, diagnostic in (
        ("outcome", "unexpected streamed success outcome"),
        ("attempt", "failed attempt"),
    ):
        late = json.dumps(
            dict(type=kind, decision_id="old", kind="success", attempt_id="a")
        )
        responses = [lines, record + "\n" + late, spend]
        with pytest.raises(Failed, match=diagnostic):
            evidence.snapshot()
    # A later, unrelated decision proves the writer reached the watermark.
    drained = record + "\n" + record.replace('"old"', '"unrelated"')
    responses = [lines, drained, spend]
    assert len(evidence.collect(session, 1)) == 1
    for extra in (
        "",
        "\n" + spend.replace("r1", "r2"),
        "\n" + spend.replace("r1", "r3").replace("success", "failed"),
    ):
        responses = [lines, drained, spend + extra]
        if extra:
            with pytest.raises(Failed):
                evidence.finish()
        else:
            assert evidence.finish() == Decimal("1")


def test_running_launcher_checks_late_charges(monkeypatch):
    output = "e2e observer ready"
    monkeypatch.setattr(evidence_module, "docker", lambda *_: output)
    evidence = Evidence("test", False, Decimal("5"))
    evidence.session()
    evidence.seen.add("r1")
    old = dict(request_id="r1", decision_id="one", cost="5")
    output = json.dumps(old)
    timeout_error = subprocess.TimeoutExpired("stub", 1)
    replies = iter([timeout_error, (b"done", None)])

    def communicate(*, timeout):
        assert timeout == 1
        reply = next(replies)
        if isinstance(reply, Exception):
            raise reply
        return reply

    proc = SimpleNamespace(returncode=0, pid=123, communicate=communicate)
    killed = []
    monkeypatch.setattr(driver.subprocess, "Popen", lambda *_, **__: nullcontext(proc))
    monkeypatch.setattr(driver.os, "killpg", lambda pid, sig: killed.append((pid, sig)))
    assert launch(["stub"], {}, ".", evidence) == b"done"
    assert not killed
    # A second spend row for the same decision must still count.
    replies = iter([timeout_error])
    output += "\n" + json.dumps(old | dict(request_id="r2", cost="1"))
    with pytest.raises(Failed, match="spend exceeded"):
        launch(["stub"], {}, ".", evidence)
    assert killed == [(proc.pid, signal.SIGKILL)]


@pytest.mark.parametrize("text", ["USD 6; exceeds --max-usd", "unavailable"])
def test_failure_reports_observed_spend(monkeypatch, capsys, text):
    def observed_spend():
        if text == "unavailable":
            raise OSError
        return Decimal("6")

    def fail(*_):
        raise Failed("stream failed")

    evidence = SimpleNamespace(
        sessions={"session": uuid4()}, observed_spend=observed_spend
    )
    monkeypatch.setattr(driver, "local_stack", lambda: nullcontext((object(), "test")))
    monkeypatch.setattr(driver, "Evidence", lambda *_: evidence)
    monkeypatch.setattr(driver, "run_scenario", fail)
    assert main(["--local", "cross"]) == 1
    err = capsys.readouterr().err
    assert f"Reported spend at failure: {text}" in err
    assert "FAIL: stream failed" in err


def test_spend_limit():
    rows = [{"cost": "0.1"}, {"cost": "0.2"}]
    check_budget(rows, Decimal("0.3"))
    for extra in ("0.000001", "NaN", "-1", "Infinity"):
        with pytest.raises(Failed):
            check_budget([*rows, {"cost": extra}], Decimal("0.3"))


def test_join_and_soft_capability(capsys):
    post = dict(status=200, assistants=0, thinking=[])
    probe = dict(decision_id="one", posts=[post])
    row = dict(
        decision_id="one",
        attempt_id="a",
        call_id="call-1",
        alias="router/auto",
        group="small",
        cost="0.001",
        status="success",
    )
    decision = dict(
        type="decision",
        decision_id="one",
        attempt_id="a",
        call_id="call-1",
        scope_hash="main",
        primary_reason="new_ask",
        secondary_reasons={},
        point="new_ask",
        rating={"act": "code", "tier": "high"},
        selected={"alias": "small", "effort": "low"},
    )
    assert not join([probe], [], [decision])
    assert not join([probe], [row], [])
    assert join([probe], [row], [decision]) == [(row, decision, post)]
    with pytest.raises(Failed):
        join([probe], [row | {"attempt_id": "b"}], [decision])
    with pytest.raises(Failed):
        join([probe], [row], [decision, dict(type="attempt", decision_id="one")])
    for pair in (
        [decision, decision | dict(attempt_id="other")],
        [decision | dict(attempt_id="other"), decision],
    ):
        with pytest.raises(Failed, match="duplicate router decision"):
            join([probe], [row], pair)
    other = dict(decision, decision_id="two", attempt_id="b", call_id="call-2")
    other_probe = dict(probe, decision_id="two")
    other_row = dict(row, decision_id="two", attempt_id="b", call_id="call-2")
    assert len(join([probe, other_probe], [row, other_row], [decision, other])) == 2
    with pytest.raises(Failed, match="mismatched LiteLLM call ID"):
        join(
            [probe, other_probe],
            [dict(other_row, call_id="call-1"), dict(row, call_id="call-2")],
            [decision, other],
        )
    owner = uuid4()
    scopes = {}
    assert check_scope(decision, "main", owner, scopes) == "main"
    assert check_scope(decision, None, owner, scopes) == "main"
    spawn = dict(decision, point="spawn", scope_hash="child")
    with pytest.raises(Failed, match="spawn in ordinary"):
        check_scope(spawn, None, owner, scopes)
    assert check_scope(spawn, None, owner, scopes, agent=True) == "child"
    for reused in (decision, spawn):
        with pytest.raises(Failed, match="scope reused"):
            check_scope(reused, None, uuid4(), scopes, agent=True)
    with pytest.raises(Failed, match="scope changed"):
        check_scope(decision, "other", owner, scopes)
    for bad in (dict(scope_hash="0" * 64), dict(primary_reason="no_scope")):
        with pytest.raises(Failed, match="unscoped"):
            check_scope(decision | bad, None, owner, scopes)
    model = dict(
        provider="mock",
        gateway_model="small",
        capability={"low": {"code": 1, "default": 3}},
    )
    catalog = dict(
        models={"small": model},
        aliasDefaults={"router/auto": "small", "router/auto-quality": "small"},
    )
    report("1", EXPLORE, "router/auto", catalog, row, decision, post, {})
    out = capsys.readouterr().out
    assert "expected explore" in out
    assert "cap 1 < 3" in out
    with pytest.raises(Failed, match="served group"):
        report(
            "1",
            EXPLORE,
            "router/auto",
            catalog,
            row | dict(group="router/auto-quality"),
            decision,
            post,
            {},
        )


def test_terminal_and_stream_tools():
    session = uuid4()
    tool = dict(
        type="assistant",
        message=dict(id="one", content=[dict(type="tool_use", id="1", name="Read")]),
    )
    reply = dict(
        type="user",
        message=dict(content=[dict(type="tool_result", tool_use_id="1")]),
    )
    done = dict(
        type="result", session_id=str(session), subtype="success", is_error=False
    )

    def run(*events):
        return check_stream("\n".join(map(json.dumps, events)), session, EXPLORE)

    assert run(tool, reply, done) == (
        1,
        {"": {tool_hash(str(session).encode(), "Read", "1")}},
    )
    for events in (
        (tool, reply),
        (tool, reply, tool, reply, done),
        (tool, done),
        (reply, tool, done),
        (tool, reply, done | {"is_error": True}),
        (tool, reply, {"type": "system", "subtype": "api_retry"}, done),
    ):
        with pytest.raises(Failed):
            run(*events)
