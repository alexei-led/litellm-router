"""Exercise the adapter with the pinned proxy and synthetic HTTP boundaries."""

import asyncio
import hashlib
from copy import deepcopy
from importlib.metadata import version
from types import SimpleNamespace

import pytest
from adapter_test_support import (
    ALIAS,
    DECISION,
    close_proxy_callback,
    keyword_case,
    load,
    snapshot_hook_body,
)
from test_fixtures_load import example


@pytest.mark.parametrize(
    "fault",
    [
        "_post_route",
        "_guard",
        "_apply_history",
        "_apply_patch",
        "_apply_route",
        "_write_metadata",
    ],
)
def test_rollback_at_provider(fault, proxy_case, modules, monkeypatch, proxy_loop):
    import httpx
    import litellm

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = keyword_case(wire)

    async def run():
        await setup(case)
        monkeypatch.setattr(litellm, "callbacks", [])
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            request = case["input"]["body"]
            response = await client.post("/v1/messages", json=request)
            assert response.status_code == 200, response.text
            original = wire.provider.pop()
            assert original[0] == "alias"
            litellm.callbacks.append(cb)
            stage = getattr(cb, fault)

            def fail(*args):
                stage(*args)
                raise RuntimeError("synthetic stage fault")

            async def fail_async(*_args):
                raise RuntimeError("synthetic stage fault")

            monkeypatch.setattr(
                cb, fault, fail_async if fault in {"_post_route", "_guard"} else fail
            )
            try:
                response = await client.post("/v1/messages", json=request)
                assert response.status_code == 200, response.text
                assert wire.provider == [original]
                assert cb.counters.get("unverified_alias_passthrough") == 1
                await cb.drain()
                assert len(wire.events) == int(fault != "_post_route")
                if wire.events:
                    assert wire.events[0][1]["kind"] == "apply_rejected"
                    assert wire.events[0][1]["reject_check"] is None
            finally:
                await close_proxy_callback(cb)

    proxy_loop.run(run())


@pytest.mark.parametrize(
    ("fault", "expected_check"),
    [
        ("named-credential", 4),
        ("user-config", 4),
        ("always-on", 4),
        ("default-on", 4),
        ("haiku-5-5", 4),
        ("haiku-dotted", 4),
        ("haiku-latest", 4),
        ("relay-no-evidence", 4),
        ("relay-default-off", None),
        ("relay-request-upstream-override", 4),
        ("relay-router-upstream-override", 4),
        ("omitted-thinking", 6),
        ("omitted-redacted-thinking", 6),
        ("empty-history", 6),
        ("history-only-omits-redacted-thinking", 6),
        ("null-user-config", None),
    ],
)
def test_recovery_requires_verified_shaping(
    fault, expected_check, proxy_case, monkeypatch
):
    import litellm

    cb, wire, setup = proxy_case
    case = load("route/recovered-alias-repair.json")
    body = snapshot_hook_body(deepcopy(case["input"]["body"]))
    reply = example(case["expect"]["reply"])
    assert isinstance(reply, dict)
    if fault in {"omitted-thinking", "omitted-redacted-thinking"}:
        ordinal = 1 if fault == "omitted-thinking" else 3
        reply["history"] = [{"op": "strip_thinking", "ordinals": [ordinal]}]
    elif fault == "empty-history":
        reply["history"] = []
    elif fault == "history-only-omits-redacted-thinking":
        reply.update(
            patch=[],
            history=[{"op": "strip_thinking", "ordinals": [3]}],
            reason="classifier_unavailable",
        )
        body["messages"].append({"role": "user", "content": "A separate new ask."})
    elif fault in {"user-config", "null-user-config"}:
        body["user_config"] = {} if fault == "user-config" else None
    if fault == "relay-request-upstream-override":
        body["api_base"] = "http://127.0.0.1:1"
    wire.reply = reply
    relay_model = "anthropic/synthetic-messages-recovery"
    deployment = {
        "haiku-5-5": {"model": "anthropic/claude-haiku-5-5"},
        "haiku-dotted": {"model": "anthropic/claude-haiku-5.5"},
        "haiku-latest": {"model": "anthropic/claude-haiku-latest"},
        "named-credential": {"litellm_credential_name": "fixture-name"},
    }.get(fault, {})
    info = {}
    if fault.startswith("relay-") or fault in {"default-on", "always-on"}:
        deployment = {"model": relay_model}
    if (fault != "relay-no-evidence" and fault.startswith("relay-")) or fault in {
        "default-on",
        "always-on",
        "haiku-dotted",
        "haiku-latest",
    }:
        info = {
            "thinking_always_on": False,
            "thinking_on_by_default": fault == "default-on",
        }

    async def run():
        token = await setup(
            case,
            deployment_params={ALIAS: deployment},
            deployment_info={ALIAS: info},
            default_litellm_params={"api_base": "http://127.0.0.1:1"}
            if fault == "relay-router-upstream-override"
            else {},
        )
        try:
            if fault == "always-on":
                from litellm.llms.anthropic.common_utils import AnthropicModelInfo

                name = relay_model.removeprefix("anthropic/")
                # Register after the Router loads deployment-level model_info.
                for key in (name, relay_model):
                    monkeypatch.setitem(
                        litellm.model_cost,
                        key,
                        {"litellm_provider": "anthropic", "thinking_always_on": True},
                    )
                assert AnthropicModelInfo.supports_model_capability(
                    name, "thinking_always_on", "anthropic"
                )
            saved = deepcopy(body)
            out = await cb.async_pre_call_hook(token, None, body, "anthropic_messages")
            assert body == saved
            await cb.drain()
            if expected_check is None:
                assert out is not body and "thinking" not in out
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
    ("model", "fallback", "defaults_group", "reject"),
    [
        (None, None, None, None),
        (None, None, ALIAS, 4),
        ("route-big", None, "route-big", 4),
        ("route-big", "route-small", "route-small", 7),
        ("route-big", None, "router-defaults", 4),
        ("route-big", "route-small", None, None),
    ],
)
def test_recovery_provider_body(
    model, fallback, defaults_group, reject, proxy_case, modules, proxy_loop
):
    import httpx

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = load("route/recovered-alias-repair.json")
    reply = example(case["expect"]["reply"])
    assert isinstance(reply, dict) and isinstance(reply["patch"], list)
    reply.update(model=model, fallbacks=[{"model": fallback}] if fallback else [])
    # Removal must win over the effort patch on a recovered explicit route.
    if model is not None:
        reply["patch"].append(
            {"op": "set", "path": "/output_config/effort", "value": "low"}
        )
    wire.reply = reply
    if fallback and reject is None:
        wire.status[model] = 500

    async def run():
        await setup(
            case,
            deployment_params={defaults_group: {"reasoning_effort": "high"}},
            default_litellm_params={"reasoning_effort": "high"}
            if defaults_group == "router-defaults"
            else {},
        )
        body = deepcopy(case["input"]["body"])
        if reject is not None:
            # The unchanged alias baseline proves LiteLLM restores thinking from effort alone.
            body.pop("thinking")
            body.pop("output_config")
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            try:
                response = await client.post(
                    "/v1/messages", json=body, headers=case["input"]["headers"]
                )
                assert response.status_code == 200, response.text
                assert [group for group, _ in wire.provider] == (
                    ["alias"]
                    if reject or model is None
                    else [model, fallback]
                    if fallback
                    else [model]
                )
                await cb.drain()
                rejected = [
                    event
                    for _, event in wire.events
                    if event.get("kind") == "apply_rejected"
                ]
                if reject is not None:
                    assert [event["reject_check"] for event in rejected] == [reject]
                    _, provider_body = wire.provider[0]
                    assert provider_body.get("thinking") or provider_body.get(
                        "output_config", {}
                    ).get("effort")
                    return
                assert not rejected
                for _, provider_body in wire.provider:
                    assert "thinking" not in provider_body
                    assert "reasoning_effort" not in provider_body
                    assert "output_config" not in provider_body
                    assert (
                        provider_body["messages"]
                        == case["expect"]["applied"]["messages"]
                    )
            finally:
                await close_proxy_callback(cb)

    proxy_loop.run(run())


@pytest.mark.parametrize("recovery", [True, False], ids=["recovery", "history-only"])
def test_alias_repair_disables_configured_fallback(
    recovery, modules, proxy_case, proxy_loop, monkeypatch
):
    import httpx
    import litellm

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = load("route/recovered-alias-repair.json")
    reply = example(case["expect"]["reply"])
    assert isinstance(reply, dict)
    body = deepcopy(case["input"]["body"])
    if not recovery:
        reply.update(patch=[], reason="classifier_unavailable")
        body["messages"].append({"role": "user", "content": "A separate new ask."})
    wire.reply = reply
    wire.status["alias"] = 500

    async def run():
        await setup(case, fallbacks=[{ALIAS: ["route-small"]}])
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            try:
                monkeypatch.setattr(litellm, "callbacks", [])
                control = await client.post("/v1/messages", json=body)
                assert control.status_code == 200, control.text
                assert [group for group, _ in wire.provider] == ["alias", "route-small"]
                wire.provider.clear()
                monkeypatch.setattr(litellm, "callbacks", [cb])
                repaired = await client.post(
                    "/v1/messages", json=body, headers=case["input"]["headers"]
                )
                assert repaired.status_code == 500, repaired.text
                assert [group for group, _ in wire.provider] == ["alias"]
                _, sent = wire.provider[0]
                assert not any(
                    block["type"] in {"thinking", "redacted_thinking"}
                    for message in sent["messages"]
                    if isinstance(message["content"], list)
                    for block in message["content"]
                )
                assert bool(sent.get("thinking")) is not recovery
            finally:
                await close_proxy_callback(cb)

    proxy_loop.run(run())


@pytest.mark.parametrize(
    ("status", "client_login", "origin_fault", "primary_status", "force_httpx"),
    [
        (None, False, None, 529, False),
        (500, False, None, 529, False),
        (500, True, None, 529, False),
        (500, False, "missing", 529, False),
        (500, False, "stamp_only", 529, False),
        (500, False, "mismatch", 529, False),
        (500, False, None, 529, True),
        (500, False, "mismatch", 529, True),
        (500, False, "missing_stamp", 529, True),
        (500, False, None, 408, False),
        (500, False, None, 501, False),
        (500, False, None, 504, False),
    ],
)
def test_fallback_reports_served_or_first_failure(
    status,
    client_login,
    origin_fault,
    primary_status,
    force_httpx,
    proxy_case,
    modules,
    monkeypatch,
    proxy_loop,
):
    import httpx
    import litellm

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = keyword_case(wire)
    assert isinstance(wire.reply, dict)
    wire.reply["fallbacks"] = [{"model": "route-big"}]
    wire.status = {"route-small": primary_status, "route-big": status}
    mapped_status = 500 if primary_status == 529 else primary_status
    first_class = {529: "overload", 408: None, 501: "server", 504: "server"}[
        primary_status
    ]
    terminal_contexts = []
    if force_httpx or origin_fault == "mismatch" or primary_status != 529:
        pytest.importorskip("litellm.proxy.anthropic_endpoints.answered_status")
    if force_httpx:
        from litellm.rust_bridge import detectors

        monkeypatch.setattr(detectors, "unsupported_tls", lambda: True)

    async def run():
        await setup(case, credential_group="route-small" if client_login else None)
        headers = {}
        if client_login:
            monkeypatch.setattr(
                proxy, "general_settings", {"forward_llm_provider_auth_headers": True}
            )
            headers = {
                "Authorization": "Bearer sk-ant-oat-TEST",
                "x-api-key": "fixture-client-api-key",
                "x-litellm-api-key": "fixture-virtual-key",
                "anthropic-beta": "oauth-2025-04-20",
            }
        monkeypatch.setattr(litellm, "callbacks", [cb])
        if origin_fault or force_httpx:
            from litellm.utils import _snapshot_exception_for_hook

            terminal_hook = cb.async_post_call_failure_hook

            async def probe_terminal(
                request_data, original_exception, user_api_key_dict, traceback_str=None
            ):
                terminal_contexts.append(type(original_exception.__context__).__name__)
                copy = _snapshot_exception_for_hook(original_exception)
                # Keep the failed deployment and provider intact; alter only provenance.
                if origin_fault == "mismatch":
                    copy.litellm_provider_origin_status = 429
                elif origin_fault == "missing_stamp":
                    copy.__dict__.pop("litellm_provider_origin_status", None)
                elif origin_fault:
                    copy.__context__ = copy.__cause__ = None
                    if origin_fault == "stamp_only":
                        copy.litellm_provider_origin_status = 529
                    else:
                        copy.__dict__.pop("litellm_provider_origin_status", None)
                return await terminal_hook(
                    request_data, copy, user_api_key_dict, traceback_str
                )

            monkeypatch.setattr(cb, "async_post_call_failure_hook", probe_terminal)
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            try:
                response = await client.post(
                    "/v1/messages", json=case["input"]["body"], headers=headers
                )
                client_status = (
                    mapped_status if version("litellm") == "1.109.0" else primary_status
                )
                assert response.status_code == (client_status if status else 200), (
                    response.text
                )
                if force_httpx:
                    assert terminal_contexts == ["BaseLLMException"]
                elif origin_fault == "mismatch":
                    assert terminal_contexts == ["RustUpstreamError"]
                assert [group for group, _ in wire.provider] == [
                    "route-small",
                    "route-big",
                ]
                assert len(wire.routes) == 1
                unverified = origin_fault not in {None, "missing_stamp"}
                event_count = 3 if status and not unverified else 2
                await wire.wait_for_events(event_count)
                await cb.drain()
                assert len(wire.events) == event_count, (
                    cb.counters.snapshot(),
                    [path for path, _ in wire.events],
                )
                attempts = [
                    event for path, event in wire.events if path == "/v1/attempt"
                ]
                assert [
                    (
                        e["model_group"],
                        e["fallback_depth"],
                        e["status"],
                        e["error_class"],
                    )
                    for e in attempts
                ] == [
                    ("route-small", None, mapped_status, first_class),
                    *([("route-big", 1, status, "server")] if status else []),
                ]
                if client_login:
                    assert attempts[0]["model_id"] != "route-small"
                    assert (
                        proxy.llm_router.registry().deployment(attempts[0]["model_id"])
                        is None
                    )
                outcomes = [
                    event for path, event in wire.events if path == "/v1/outcome"
                ]
                if unverified:
                    assert not outcomes
                    assert cb.counters.get("failure_hook_unverified") >= 1
                    return
                (outcome,) = outcomes
                if status:
                    assert (
                        outcome["kind"],
                        outcome["status"],
                        outcome["error_class"],
                    ) == ("failure", mapped_status, first_class)
                else:
                    assert response.headers["x-router-decision"] == DECISION
                    assert outcome["kind"] == "success"
                    assert outcome["served"]["model_group"] == "route-big"
                    assert outcome["usage"] == {
                        "input": 4,
                        "output": 2,
                        "cache_read": 0,
                        "cache_write": 0,
                    }
                    assert (
                        outcome["output_fingerprint"]
                        == hashlib.sha256(b"fixture response").hexdigest()
                    )
            finally:
                await close_proxy_callback(cb)

    proxy_loop.run(run())


def test_answered_http_error_keeps_mapped_status_without_origin_stamp(modules):
    import httpx
    from litellm.exceptions import InternalServerError
    from litellm.litellm_core_utils.exception_mapping_utils import exception_type
    from litellm.llms.base_llm.chat.transformation import BaseLLMException

    # v1.110.0: exception_mapping_utils.py:698–705, answered_status.py:42–53.
    answered_status = pytest.importorskip(
        "litellm.proxy.anthropic_endpoints.answered_status"
    )
    adapter, _ = modules
    response = httpx.Response(
        529, request=httpx.Request("POST", "http://fixture/v1/messages")
    )
    with pytest.raises(InternalServerError) as failure:
        try:
            response.raise_for_status()
        except httpx.HTTPStatusError as upstream:
            try:
                raise BaseLLMException(
                    status_code=529, message="fixture overload", response=response
                ) from upstream
            except BaseLLMException as provider_error:
                raise exception_type(
                    "fixture", provider_error, "anthropic"
                ) from provider_error
    answered = answered_status.with_answered_status(failure.value)
    answered.__dict__.pop("litellm_provider_origin_status", None)
    assert answered.status_code == 529
    assert adapter.classify_exception(answered) == (500, "overload")
    assert adapter.verified_pre_open_failure(answered, "anthropic")


@pytest.mark.parametrize(
    ("provider", "reported", "failed_id", "status", "source", "opened", "success"),
    [
        ("bedrock", "bedrock", "effective-id", 429, "http", False, True),
        ("vertex_ai", "vertex_ai", "effective-id", 429, "http", False, True),
        ("azure", "azure", "effective-id", 429, "http", False, True),
        ("anthropic", "anthropic", "unknown-id", 429, "http", False, False),
        ("bedrock", "anthropic", "effective-id", 429, "http", False, False),
        ("bedrock", "bedrock", "effective-id", 429, "synthesized", False, False),
        ("bedrock", "bedrock", "effective-id", 400, "local", False, False),
        ("bedrock", "bedrock", "effective-id", 400, "http", False, True),
        ("bedrock", "bedrock", "effective-id", 429, "http", True, False),
    ],
)
def test_terminal_failure_matches_the_stamped_serving_provider(
    modules, monkeypatch, provider, reported, failed_id, status, source, opened, success
):
    import httpx
    from litellm.exceptions import BadRequestError, RateLimitError
    from litellm.llms.anthropic.messages.native.transformation import (
        AnthropicMessagesConfig,
    )
    from litellm.llms.base_llm.chat.transformation import BaseLLMException
    from litellm.utils import _snapshot_exception_for_hook

    adapter, proxy = modules
    cb = adapter.RouterAdapter()
    params = SimpleNamespace(
        model=f"{provider}/test-model", custom_llm_provider=provider
    )
    deployment = SimpleNamespace(litellm_params=params)
    registry = SimpleNamespace(deployment={"static-id": deployment}.get)
    monkeypatch.setattr(proxy, "llm_router", SimpleNamespace(registry=lambda: registry))
    attempts, outcomes = [], []
    monkeypatch.setattr(cb, "_enqueue_attempt", attempts.append)
    monkeypatch.setattr(cb, "_enqueue_outcome", outcomes.append)
    stamp = adapter._AttemptStamp("synthetic-receipt", DECISION, False)
    stamp.opened = opened
    metadata = {adapter.INTERNAL_KEY: stamp, "model_group": "route-small"}
    if source == "local":
        with pytest.raises(BaseLLMException) as local:
            AnthropicMessagesConfig._translate_reasoning_effort_to_anthropic(
                "anthropic.claude-sonnet-5-5",
                {"reasoning_effort": "invalid"},
                4096,
                provider,
            )
        assert local.value.status_code == status
        native = local.value
    else:
        request = httpx.Request("POST", "http://fixture/v1/messages")
        response = httpx.Response(status, request=request)
        native = BaseLLMException(
            status_code=status,
            message="fixture failure",
            response=response,
            status_code_is_synthesized=source == "synthesized",
        )
        native.__cause__ = httpx.HTTPStatusError(
            "fixture failure", request=request, response=response
        )
    error_type = BadRequestError if status == 400 else RateLimitError
    exception = error_type("fixture failure", model="test-model", llm_provider=reported)
    exception.__context__ = native
    snapshot = _snapshot_exception_for_hook(exception)
    exception.failed_deployment_id = failed_id

    async def run():
        await cb.async_post_call_failure_deployment_hook(
            {
                "model_info": {"id": "effective-id", "original_model_id": "static-id"},
                "litellm_metadata": metadata,
            },
            snapshot,
            "anthropic_messages",
        )
        for _ in range(2):
            await cb.async_post_call_failure_hook(
                {"litellm_metadata": metadata}, exception, None
            )

    asyncio.run(run())
    error_class = "invalid_request" if status == 400 else "rate_limit"
    assert [(event["model_id"], event["error_class"]) for event in attempts] == [
        ("effective-id", error_class)
    ]
    assert [(event["kind"], event["error_class"]) for event in outcomes] == (
        [("failure", error_class)] if success else []
    )


def test_litellm_session_fallback_at_pre_call(
    proxy_case, modules, monkeypatch, proxy_loop
):
    import httpx
    import litellm

    cb, wire, setup = proxy_case
    adapter, proxy = modules
    case = keyword_case(wire)
    parent = "parent-session-01"
    seen = []
    original = cb.async_pre_call_hook

    async def observe(user_api_key_dict, cache, data, call_type):
        seen.append(
            (
                call_type,
                data.get("litellm_session_id"),
                cb._header(cb._request_headers(data), "x-parent-session-id"),
                (data.get("litellm_metadata") or {}).get(
                    adapter._LITELLM_CHILD_SESSION_KEY
                ),
            )
        )
        return await original(user_api_key_dict, cache, data, call_type)

    async def run():
        await setup(case)
        monkeypatch.setattr(cb, "async_pre_call_hook", observe)
        monkeypatch.setattr(litellm, "callbacks", [cb])
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            try:
                cases = [
                    (
                        {"x-litellm-session-id": "direct-session-01"},
                        "direct-session-01",
                        None,
                        None,
                    ),
                    (
                        {
                            "x-litellm-session-id": "child-session-01",
                            "x-parent-session-id": parent,
                        },
                        "child-session-01",
                        parent,
                        "child-session-01",
                    ),
                    (
                        {
                            "x-session-id": "child-session-02",
                            "x-parent-session-id": parent,
                        },
                        parent,
                        parent,
                        "child-session-02",
                    ),
                    (
                        {
                            "x-session-id": "child-session-03",
                            "x-parent-session-id": parent,
                        },
                        parent,
                        parent,
                        "child-session-03",
                    ),
                    ({}, None, None, None),
                    ({"x-parent-session-id": parent}, parent, parent, "main"),
                ]
                for headers, _, _, child in cases:
                    body = case["input"]["body"]
                    if child == "main":
                        body = {**body, "metadata": {"user_id": "user_session_main"}}
                    response = await client.post(
                        "/v1/messages", json=body, headers=headers
                    )
                    assert response.status_code == 200, response.text
                await wire.wait_for_events(len(cases))
                await cb.drain()
                assert cb.counters.get("event_send_failure") == 0
                assert cb.counters.get("queue_drain_timeout") == 0
                assert len(wire.issued_receipts) == len(cases)
                assert sorted(
                    event["receipt"]
                    for path, event in wire.events
                    if path == "/v1/outcome"
                ) == sorted(wire.issued_receipts)
                assert seen == [
                    ("anthropic_messages", session, parent_header, child)
                    for _, session, parent_header, child in cases
                ]
                identities = [route["identity"] for route in wire.routes]
                assert [(i["session"], i["child"]) for i in identities] == [
                    (None if child == "main" else session, child or "main")
                    for _, session, _, child in cases
                ]
                # Same framing as contract §3 and Go's state.ScopeHash.
                fields = ("tenant", "group", "principal", "session", "child")
                sibling_keys = [
                    hashlib.sha256(
                        "\x1f".join(i[field] for field in fields).encode()
                    ).hexdigest()
                    for i in identities
                    if i["session"] == parent
                ]
                assert len(sibling_keys) == len(set(sibling_keys)) == 2
            finally:
                await close_proxy_callback(cb)

    proxy_loop.run(run())
