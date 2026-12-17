"""Exercise the adapter with the pinned proxy and synthetic HTTP boundaries."""

import asyncio
from copy import deepcopy
from threading import Lock
from types import SimpleNamespace

import pytest
from adapter_test_support import (
    ALIAS,
    CASES,
    KEY,
    keyword_case,
    load,
    snapshot_hook_body,
)
from test_fixtures_load import example, match


def test_non_alias_bypasses_router_with_alias_positive_control(proxy_case):
    cb, wire, setup = proxy_case
    case = load("route/no-team-default-group.json")
    wire.reply = example(case["expect"]["reply"])

    async def run():
        token = await setup(case)
        try:
            body = snapshot_hook_body(deepcopy(case["input"]["body"]))
            body["model"] = "claude-haiku-5-5"
            result = await cb.async_pre_call_hook(
                token, None, body, "anthropic_messages"
            )
            assert result is body
            assert result["model"] == "claude-haiku-5-5"
            assert wire.routes == []

            alias_body = snapshot_hook_body(case["input"]["body"])
            result = await cb.async_pre_call_hook(
                token, None, alias_body, "anthropic_messages"
            )
            assert result["model"] == "route-small"
            assert len(wire.routes) == 1
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize(
    ("models", "allowed"),
    [
        (["router/auto", "route-small"], ["router/auto", "route-small"]),
        (["route-*"], ["route-small", "route-big", "route-other", "route-peak"]),
        (
            ["all-team-models"],
            [
                "router/auto",
                "route-small",
                "route-big",
                "route-other",
                "route-peak",
                "standin-group",
            ],
        ),
        (
            [],
            [
                "router/auto",
                "route-small",
                "route-big",
                "route-other",
                "route-peak",
                "standin-group",
            ],
        ),
    ],
)
def test_teamless_key_model_projection(proxy_case, models, allowed):
    cb, wire, setup = proxy_case
    case = load("route/no-team-default-group.json")
    wire.reply = example(case["expect"]["reply"])

    async def run():
        token = await setup(case)
        token.models = models
        try:
            result = await cb.async_pre_call_hook(
                token,
                None,
                snapshot_hook_body(case["input"]["body"]),
                "anthropic_messages",
            )
            assert result["model"] == "route-small"
            [route] = wire.routes
            assert route["allowed_models"] == allowed
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize("group", ["", 1, "x\x1fy", "é" * 129, "\ud800"])
def test_invalid_present_team_id_does_not_use_default(modules, group):
    adapter, _ = modules
    callback = adapter.RouterAdapter(
        adapter.AdapterConfig(default_group="scope-default")
    )
    token = SimpleNamespace(
        team_id=group, user_id="user", metadata={"tenant_id": "tenant"}
    )
    with pytest.raises(ValueError, match="Invalid team ID"):
        callback._identity(token, {})


@pytest.mark.parametrize("name", CASES)
def test_route_fixture(name, modules, proxy_case, monkeypatch, caplog):
    import httpx

    cb, wire, setup = proxy_case
    case = load(f"route/{name}.json")
    if case.get("status") == "draft":
        pytest.skip(case["blocked_by"])
    if config := case["given"].get("adapter"):
        adapter, _ = modules
        monkeypatch.setattr(
            cb,
            "_config",
            adapter.AdapterConfig.from_mapping(
                {
                    "service_url": cb.config.service_url,
                    "key_file": cb.config.key_file,
                    **config,
                }
            ),
        )
    incoming, expected = case["input"], case["expect"]
    wire.reply = example(expected["reply"])
    if expected["projection"] and not expected["projection"]["attempt_id"].startswith(
        "<"
    ):
        monkeypatch.setattr(cb, "_uuid", lambda: expected["projection"]["attempt_id"])

    def sidecar(request: httpx.Request) -> httpx.Response:
        assert request.method == "POST"
        status, body = wire.handle(request.url.path, request.headers, request.content)
        return (
            httpx.Response(status)
            if body is None
            else httpx.Response(status, json=body)
        )

    async def exercise():
        token = await setup(case)
        body = deepcopy(incoming["body"])
        guard = case["given"].get("guard", {})
        if "stream_options_models" in guard:
            from litellm.proxy.common_request_processing import (
                model_deployments_support_stream_options,
                stream_usage_tracking_updates,
            )

            _, proxy = modules

            def supports(group):
                return model_deployments_support_stream_options(
                    group, proxy.llm_router, token.team_id
                )

            groups = [body["model"], wire.reply["model"]] + [
                row["model"] for row in wire.reply["fallbacks"]
            ]
            assert {group for group in groups if supports(group)} == set(
                guard["stream_options_models"]
            )
            body.update(
                stream_usage_tracking_updates(
                    data=body,
                    general_settings=proxy.general_settings,
                    route_type="anthropic_messages",
                    supports_stream_options=lambda: supports(body["model"]),
                )
            )
            if proxy.general_settings.get("always_include_stream_usage") is True:
                assert body["stream_options"] == {"include_usage": True}
        body["litellm_metadata"] = {
            "headers": incoming["headers"],
            "private": "raw-metadata-sentinel",
        }
        snapshot_hook_body(body)
        captured = deepcopy(body)
        if case["given"].get("apply_fault"):
            original_patch = cb._apply_patch

            def fault(data, reply):
                original_patch(data, reply)
                raise RuntimeError("synthetic apply failure")

            monkeypatch.setattr(cb, "_apply_patch", fault)
        try:
            out = await cb.async_pre_call_hook(
                token, None, body, incoming.get("call_type", "anthropic_messages")
            )
            assert body == captured
            if expected["applied"] == "unchanged":
                if (
                    wire.reply is not None
                    and "status" not in wire.reply
                    and wire.reply["model"] is None
                ):
                    assert {
                        k: v
                        for k, v in out.items()
                        if k
                        not in {"metadata", "litellm_metadata", "proxy_server_request"}
                    } == incoming["body"]
                else:
                    assert out is body
            else:
                assert {
                    k: v
                    for k, v in out.items()
                    if k
                    not in {
                        "metadata",
                        "litellm_metadata",
                        "proxy_server_request",
                        "context_window_fallbacks",
                        "content_policy_fallbacks",
                    }
                    and (k != "fallbacks" or k in expected["applied"])
                } == expected["applied"]
            await cb.drain()
            if expected["projection"] is None:
                assert not wire.routes
            elif name == "no-scope":
                assert wire.routes[0]["identity"]["session"] is None
            else:
                assert len(wire.routes) == 1
                assert match(expected["projection"], wire.routes[0])
            if outcome := expected.get("outcome"):
                [(path, actual)] = wire.events
                assert path == "/v1/outcome" and match(outcome, actual)
                assert actual["receipt"] == wire.last_receipt
            else:
                assert not wire.events
            if name == "apply-fault":
                assert cb.counters.get("unverified_alias_passthrough") == 1
                await cb.async_log_success_event(
                    {"litellm_metadata": out["litellm_metadata"]}, {}, None, None
                )
                await cb.drain()
                assert len(wire.events) == 1
        finally:
            await cb.aclose()

    async def run():
        # These cases check routing and guard behavior, not whether the
        # threaded loopback server can answer within the route deadline.
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(sidecar), trust_env=False
        ) as client:
            monkeypatch.setattr(cb, "_http_client", client)
            await exercise()

    asyncio.run(run())

    def texts(value):
        if isinstance(value, dict):
            for key, child in value.items():
                if key in {"text", "thinking", "signature"} and isinstance(child, str):
                    yield child
                else:
                    yield from texts(child)
        elif isinstance(value, list):
            for child in value:
                yield from texts(child)

    for marker in (
        KEY.decode(),
        "raw-metadata-sentinel",
        wire.last_receipt,
        *texts(incoming["body"]),
    ):
        if marker and len(marker) > 8:
            assert marker not in caplog.text


def test_shared_vectors(modules):
    adapter, _ = modules
    for fixture in load("vectors/projection.json"):
        if fixture["expect"] is None:
            with pytest.raises((ValueError, TypeError)):
                adapter.project_request(fixture["input"])
        else:
            assert adapter.project_request(fixture["input"]) == fixture["expect"], (
                fixture["name"]
            )
    for fixture in load("vectors/fingerprint.json"):
        assert (
            adapter.output_fingerprint({"content": fixture["input"]})
            == fixture["expect"]
        )
    fixture = load("http/valid-signature.json")
    req = fixture["request"]
    assert (
        adapter.sign(
            fixture["key"].encode(),
            fixture["now_ms"],
            req["method"],
            req["path"],
            req["body"].encode(),
        )
        == req["headers"]["x-router-sig"]
    )


def test_nested_removals_drop_empty_parents_and_keep_siblings(modules):
    adapter, _ = modules
    body = {
        "thinking": {"type": "adaptive"},
        "output_config": {"effort": "high", "format": {"type": "json_schema"}},
    }
    patch = [
        {"op": "remove", "path": "/thinking/type"},
        {"op": "remove", "path": "/output_config/effort"},
    ]
    out = adapter.RouterAdapter()._apply_patch(body, {"patch": patch})
    assert out == {"output_config": {"format": {"type": "json_schema"}}}
    assert body == {
        "thinking": {"type": "adaptive"},
        "output_config": {"effort": "high", "format": {"type": "json_schema"}},
    }


@pytest.mark.parametrize(
    ("source", "fallback", "expected_check"),
    [
        ("none", False, None),
        ("router", False, 4),
        ("deployment", False, 4),
        ("deployment", True, 7),
        ("router-enables-stream", False, 4),
        ("deployment-enables-stream", True, 7),
        ("explicit-nonstream", False, None),
        ("none", True, None),
        ("null-user-config", False, None),
        ("forwarded-key", False, None),
        ("forwarded-base", False, None),
        ("forwarded-key-stream", False, 4),
        ("forwarded-base-stream", True, 7),
        ("forwarded-key-late-stream", False, 4),
        ("forwarded-key-opaque", False, 4),
        ("request-router", False, 4),
    ],
)
def test_stream_options_from_late_defaults(
    source, fallback, expected_check, proxy_case
):
    cb, wire, setup = proxy_case
    case = load("route/stream-options-absent.json")
    case["given"]["guard"]["stream_options_models"] = (
        [ALIAS, "route-big"] if fallback else [ALIAS]
    )
    request = case["input"]["body"] | {"stream": source != "explicit-nonstream"}
    if source.endswith("-enables-stream"):
        request.pop("stream")
    if source == "null-user-config":
        request["user_config"] = None
    elif source.startswith("forwarded-") or source == "request-router":
        if source not in {"forwarded-key-stream", "forwarded-base-stream"}:
            request.pop("stream")
        request["user_config"] = {}
        if source.startswith("forwarded-key"):
            request["api_key"] = "fixture-forwarded-key"
        elif source.startswith("forwarded-base"):
            request["api_base"] = "http://127.0.0.1:1"
        if source == "forwarded-key-opaque":
            request["litellm_credential_name"] = "fixture-late-params"
    body = snapshot_hook_body(request)
    reply = example(case["expect"]["reply"])
    assert isinstance(reply, dict)
    reply["fallbacks"] = [{"model": "route-small"}] if fallback else []
    wire.reply = reply
    stream_default: dict[str, object] = {"stream_options": {"include_usage": True}}
    if source.endswith("-enables-stream") or source == "explicit-nonstream":
        stream_default["stream"] = True

    async def run():
        token = await setup(
            case,
            deployment_params={
                "route-small" if fallback else "route-big": stream_default
            }
            if source.startswith("deployment")
            else None,
            default_litellm_params=stream_default
            if source.startswith("router") or source == "explicit-nonstream"
            else {"stream": True}
            if source == "forwarded-key-late-stream"
            else {},
        )
        try:
            out = await cb.async_pre_call_hook(token, None, body, "anthropic_messages")
            await cb.drain()
            assert "stream_options" not in body
            if expected_check is None:
                assert out["model"] == "route-big" and "stream_options" not in out
                assert out["fallbacks"] == reply["fallbacks"]
                assert not wire.events
            else:
                assert out is body
                assert [
                    e["reject_check"]
                    for path, e in wire.events
                    if path == "/v1/outcome"
                ] == [expected_check]
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize(
    ("session", "child", "headers", "expected"),
    [
        ("root", None, {}, ("root", "main")),
        ("root", "", {}, ("root", "main")),
        ("root", "child", {}, ("root", "child")),
        ("root", "main", {}, (None, "main")),
        ("é" * 128, "é" * 128, {}, ("é" * 128, "é" * 128)),
        ("é" * 129, "child", {}, (None, "main")),
        ("root", "é" * 129, {}, (None, "main")),
        (
            "root\x1fother",
            "child",
            {"x-parent-session-id": "other-root"},
            (None, "main"),
        ),
        ("root", "child\x1fother", {}, (None, "main")),
        ("root", "\ud800", {}, (None, "main")),
        (1, "child", {}, (None, "main")),
        ("root", False, {}, (None, "main")),
        (None, "child", {}, (None, "main")),
        (
            "root",
            "child",
            {"X-Claude-Code-Session-Id": "claude-root"},
            ("claude-root", "main"),
        ),
        (
            "root",
            "child",
            {"X-Claude-Code-Agent-Id": "claude-child"},
            (None, "claude-child"),
        ),
        (
            "root",
            "child",
            {
                "X-Claude-Code-Session-Id": "x" * 257,
                "X-Claude-Code-Agent-Id": "legacy\x1fchild",
            },
            ("x" * 257, "legacy\x1fchild"),
        ),
    ],
)
def test_litellm_scope_validation_preserves_claude_headers(
    modules, session, child, headers, expected
):
    adapter, _ = modules
    cb = adapter.RouterAdapter()
    token = SimpleNamespace(
        metadata={"tenant_id": "tenant-a"}, team_id="team", user_id="user"
    )
    identity = cb._identity(
        token,
        {
            "litellm_session_id": session,
            "litellm_metadata": {
                "headers": headers,
                "_complexity_router_child_session_id": child,
            },
        },
    )
    assert (identity["session"], identity["child"]) == expected


@pytest.mark.parametrize(("group", "check"), [("route-small", 4), ("route-big", 7)])
@pytest.mark.parametrize("covered", [False, True])
@pytest.mark.parametrize("tag_source", ["deployment", "router-defaults"])
def test_serving_deployment_tags_control_post_call_coverage(
    group,
    check,
    covered,
    tag_source,
    proxy_case,
    monkeypatch,
):
    import litellm
    from litellm.integrations.custom_guardrail import CustomGuardrail
    from litellm.router_strategy.tag_based_routing import get_tags_from_request_kwargs
    from litellm.types.guardrails import GuardrailEventHooks

    cb, wire, setup = proxy_case
    case = keyword_case(wire)
    assert isinstance(wire.reply, dict)
    wire.reply["fallbacks"] = [{"model": "route-big"}]

    class ScopedMarker(CustomGuardrail):
        def should_run_guardrail(self, data, event_type):
            return super().should_run_guardrail(
                data, event_type
            ) and "fixture-scan" in get_tags_from_request_kwargs(data)

    async def run():
        if tag_source == "router-defaults":
            entries = {group: ["fixture-post"]}
            if covered:
                entries[ALIAS] = ["fixture-post"]
            token = await setup(
                case,
                guardrails=entries,
                default_litellm_params={"metadata": {"tags": ["fixture-scan"]}},
            )
        else:
            # The tagged deployment is second in the same group, not first.
            token = await setup(case, tagged_group=group)
        marker = ScopedMarker(
            guardrail_name="fixture-post",
            event_hook=GuardrailEventHooks.post_call,
            default_on=tag_source == "deployment",
        )
        monkeypatch.setattr(litellm, "callbacks", [cb, marker])
        body = case["input"]["body"]
        body["litellm_metadata"] = {
            "tags": ["fixture-scan"] if covered and tag_source == "deployment" else []
        }
        snapshot_hook_body(body)
        if covered and tag_source == "router-defaults":
            body["metadata"] = {"guardrails": ["fixture-post"]}
        original = deepcopy(body)
        try:
            result = await cb.async_pre_call_hook(
                token, None, body, "anthropic_messages"
            )
            await cb.drain()
            assert body == original
            if covered:
                assert result["model"] == "route-small"
                assert result["fallbacks"] == [{"model": "route-big"}]
                assert not wire.events
            else:
                assert result is body
                assert [event["reject_check"] for _, event in wire.events] == [check]
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize("null_model", [False, True])
def test_apply_with_live_span_and_alias_keyword(null_model, proxy_case):
    cb, wire, setup = proxy_case
    case = keyword_case(wire)
    assert isinstance(wire.reply, dict)
    if null_model:
        wire.reply.update(model=None, patch=[])
    span = Lock()

    async def run():
        token = await setup(case)
        body = case["input"]["body"]
        body["litellm_metadata"] = {
            "litellm_parent_otel_span": span,
            "spend_logs_metadata": {"original": "kept"},
        }
        if null_model:
            body.pop("litellm_metadata")
        snapshot_hook_body(body)
        try:
            result = await cb.async_pre_call_hook(
                token, None, body, "anthropic_messages"
            )
            assert result["model"] == (ALIAS if null_model else "route-small")
            assert result["messages"] == case["expect"]["applied"]["messages"]
            if not null_model:
                assert result["litellm_metadata"]["litellm_parent_otel_span"] is span
                assert body["litellm_metadata"]["spend_logs_metadata"] == {
                    "original": "kept"
                }
            await cb.drain()
            assert not wire.events
        finally:
            await cb.aclose()

    asyncio.run(run())
