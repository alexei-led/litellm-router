"""Exercise the adapter with the pinned proxy and synthetic HTTP boundaries."""

import asyncio
import hmac
import os
import runpy
from copy import deepcopy
from importlib import metadata
from types import SimpleNamespace

import pytest
from adapter_test_support import (
    ADAPTER_DIR,
    ALIAS,
    NOW,
    keyword_case,
    snapshot_hook_body,
)


@pytest.mark.parametrize("installed", ["1.108.9", "1.109.0rc1", None])
def test_unsupported_version_warns_once_and_never_routes(
    modules, monkeypatch, caplog, installed
):
    def installed_version(name):
        assert name == "litellm"
        if installed is None:
            raise metadata.PackageNotFoundError(name)
        return installed

    monkeypatch.setattr(metadata, "version", installed_version)
    with caplog.at_level("WARNING", logger="LiteLLM Proxy"):
        namespace = runpy.run_path(str(ADAPTER_DIR / "router_adapter.py"))
        callback = namespace["proxy_handler_instance"]

        def unexpected(*_args):
            pytest.fail("unsupported LiteLLM entered routing preconditions")

        monkeypatch.setattr(callback, "_identity", unexpected)
        body = {"model": ALIAS, "messages": []}
        for _ in range(3):
            assert (
                asyncio.run(
                    callback.async_pre_call_hook(None, None, body, "anthropic_messages")
                )
                is body
            )
        assert callback.counters.get("unverified_alias_passthrough") == 3
        assert callback.counters.get("unsupported_litellm_version") == 3
    warnings = [r for r in caplog.records if r.name == "LiteLLM Proxy"]
    assert len(warnings) == 1
    assert warnings[0].levelname == "WARNING"
    assert (installed or "unknown") in warnings[0].getMessage()
    assert "1.109.0" in warnings[0].getMessage()


def test_unsupported_version_loads_when_warning_handler_raises(
    modules, monkeypatch, caplog
):
    import logging

    emitted = []

    class BrokenHandler(logging.Handler):
        def emit(self, record):
            emitted.append(record.levelno)
            raise RuntimeError("fixture logging failure")

    monkeypatch.setattr(metadata, "version", lambda _name: "1.108.9")
    logger = logging.getLogger("LiteLLM Proxy")
    handler = BrokenHandler()
    logger.addHandler(handler)
    try:
        with caplog.at_level(logging.WARNING, logger=logger.name):
            namespace = runpy.run_path(str(ADAPTER_DIR / "router_adapter.py"))
    finally:
        logger.removeHandler(handler)
    assert emitted == [logging.WARNING]
    assert namespace["_LITELLM_VERSION"] is None


@pytest.mark.parametrize(
    "failure",
    [
        "defaults",
        "callback_order",
        "deployment",
        "deployments",
        "message_logging",
        "policy_signature",
        "thinking_capability_signature",
    ],
)
def test_unsupported_surface_keeps_alias_before_route(
    modules, proxy_case, monkeypatch, caplog, failure
):
    import litellm
    from litellm.integrations.custom_logger import CustomLogger

    adapter, proxy = modules
    cb, wire, setup = proxy_case
    case = keyword_case(wire)

    class Earlier(CustomLogger):
        async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
            return data

    async def run():
        token = await setup(case)
        if failure == "defaults":
            monkeypatch.setattr(
                proxy, "llm_router", SimpleNamespace(registry=proxy.llm_router.registry)
            )
        elif failure == "callback_order":
            monkeypatch.setattr(litellm, "callbacks", [Earlier(), cb])
        elif failure == "message_logging":
            monkeypatch.delattr(cb, "message_logging")
        elif failure == "policy_signature":
            from litellm.proxy.policy_engine.policy_registry import PolicyRegistry

            monkeypatch.setattr(
                PolicyRegistry, "get_all_policies", classmethod(lambda cls, team_id: {})
            )
        elif failure == "thinking_capability_signature":
            from litellm.llms.anthropic.common_utils import AnthropicModelInfo

            monkeypatch.setattr(
                AnthropicModelInfo,
                "supports_model_capability",
                staticmethod(lambda model: False),
            )
        else:
            registry = type(proxy.llm_router.registry())
            # Keep the method callable, but break the shape the adapter uses.
            monkeypatch.setattr(registry, failure, lambda self, *, other: None)
        body = snapshot_hook_body(case["input"]["body"])
        adapter._required_litellm_symbols.cache_clear()
        try:
            for _ in range(2):
                assert (
                    await cb.async_pre_call_hook(
                        token, None, body, "anthropic_messages"
                    )
                    is body
                )
            assert wire.routes == []
            assert cb.counters.get("unverified_alias_passthrough") == 2
            assert cb.counters.get("unsupported_litellm_surface") == 2
            if failure == "deployment":
                sanitized = await cb.async_pre_call_deployment_hook(
                    {
                        "proxy_server_request": {},
                        "model_info": {"id": "fixture"},
                        "api_key": "fixture-client-key",
                        "headers": {
                            "x-api-key": "fixture-client-key",
                            "x-trace": "fixture",
                        },
                    },
                    "anthropic_messages",
                )
                assert sanitized is not None
                assert "api_key" not in sanitized
                assert sanitized["headers"] == {"x-trace": "fixture"}
        finally:
            adapter._required_litellm_symbols.cache_clear()
            await cb.aclose()

    with caplog.at_level("WARNING", logger="LiteLLM Proxy"):
        asyncio.run(run())
    assert sum("routing surface" in r.getMessage() for r in caplog.records) == 1


@pytest.mark.parametrize(
    ("module", "symbol", "field"),
    [
        ("integrations.custom_guardrail", "guardrail_entry_names", None),
        (
            "integrations.custom_logger",
            "CustomLogger",
            "async_post_call_streaming_iterator_hook",
        ),
        ("litellm_core_utils.routing_common_utils", "provider_for_generic_call", None),
        ("litellm_core_utils.redact_messages", "should_redact_message_logging", None),
        ("types.router", "Deployment", "model_info"),
        ("types.router", "LiteLLM_Params", "api_base"),
        ("types.router", "ModelInfo", "id"),
        ("types.utils", "StandardLoggingPayload", "api_base"),
        ("types.utils", "StandardLoggingMetadata", "usage_object"),
        ("constants", "BAGGAGE_MAPPED_TAGS_METADATA_KEY", None),
        ("constants", "ROUTING_REQUEST_TAGS_METADATA_KEY", None),
        ("constants", "REDACTED_BY_LITELLM", None),
        ("types.guardrails", "GuardrailEventHooks", None),
        ("proxy.policy_engine.policy_registry", "POLICY_VERSION_ID_PREFIX", None),
        ("proxy.policy_engine.policy_registry", "PolicyRegistry", "get_all_policies"),
        (
            "proxy.policy_engine.policy_registry",
            "PolicyRegistry",
            "get_policy_by_id_for_request",
        ),
        ("proxy.policy_engine.policy_registry", "PolicyRegistry", "is_initialized"),
        (
            "proxy.policy_engine.attachment_registry",
            "AttachmentRegistry",
            "get_all_attachments",
        ),
    ],
)
def test_missing_dependency_does_not_request_a_route(
    modules, proxy_case, monkeypatch, module, symbol, field
):
    from importlib import import_module

    adapter, _ = modules
    cb, wire, setup = proxy_case
    case = keyword_case(wire)

    async def run():
        token = await setup(case)
        body = snapshot_hook_body(case["input"]["body"])
        loaded = import_module(f"litellm.{module}")
        try:
            with monkeypatch.context() as patch:
                if field is None:
                    patch.delattr(loaded, symbol)
                else:
                    target = getattr(loaded, symbol)
                    if field in getattr(target, "model_fields", {}):
                        patch.delitem(target.model_fields, field)
                    elif field in target.__annotations__:
                        patch.delitem(target.__annotations__, field)
                    else:
                        patch.delattr(target, field)
                adapter._required_litellm_symbols.cache_clear()
                result = await cb.async_pre_call_hook(
                    token, None, body, "anthropic_messages"
                )
                assert result is body
                assert not wire.routes
                assert cb.counters.get("unsupported_litellm_surface") == 1
        finally:
            adapter._required_litellm_symbols.cache_clear()
            await cb.aclose()

    asyncio.run(run())


def test_v2_callback_effects_do_not_block_routing(proxy_case, monkeypatch):
    import litellm

    logger = pytest.importorskip("litellm.integrations.custom_logger_v2.logger")
    cb, wire, setup = proxy_case
    case = keyword_case(wire)

    class ResponseHeaders(logger.CustomLoggerV2):
        @logger.on(logger.Hook.response_headers, writes={logger.Field.response_headers})
        async def response_headers(self, view, ctx):
            return None

    async def run():
        token = await setup(case)
        monkeypatch.setattr(litellm, "callbacks", [cb, ResponseHeaders()])
        try:
            result = await cb.async_pre_call_hook(
                token,
                None,
                snapshot_hook_body(case["input"]["body"]),
                "anthropic_messages",
            )
            assert result["model"] == "route-small"
            assert len(wire.routes) == 1
        finally:
            await cb.aclose()

    asyncio.run(run())


def test_newer_version_routes_when_surface_matches(
    modules, proxy_case, monkeypatch, caplog
):
    import litellm

    cb, wire, setup = proxy_case
    case = keyword_case(wire)

    async def run():
        token = await setup(case)
        monkeypatch.setattr(metadata, "version", lambda _name: "1.999.0")
        adapter = runpy.run_path(str(ADAPTER_DIR / "router_adapter.py"))
        callback = adapter["RouterAdapter"](cb.config, wall_clock_ms=lambda: NOW)
        monkeypatch.setattr(litellm, "callbacks", [callback])
        try:
            for _ in range(2):
                result = await callback.async_pre_call_hook(
                    token,
                    None,
                    snapshot_hook_body(deepcopy(case["input"]["body"])),
                    "anthropic_messages",
                )
                assert result["model"] == "route-small"
            assert len(wire.routes) == 2
        finally:
            await callback.aclose()

    with caplog.at_level("WARNING", logger="LiteLLM Proxy"):
        asyncio.run(run())
    assert (
        sum(
            "1.999.0" in r.getMessage() and "conformance" in r.getMessage()
            for r in caplog.records
        )
        == 1
    )


def test_passthrough_warning_is_per_reason_rate_limited_and_data_free(
    modules, monkeypatch, caplog
):
    adapter, _ = modules
    now = 0.0
    callback = adapter.RouterAdapter(adapter.AdapterConfig(), clock=lambda: now)
    monkeypatch.setattr(callback, "_has_compatible_surface", lambda: True)
    body = {"model": "router/synthetic-private-alias", "messages": []}

    def precondition_error(*_args):
        raise ValueError("synthetic-private-exception")

    async def run():
        nonlocal now
        monkeypatch.setattr(callback, "_identity", precondition_error)
        for timestamp in (0.0, 1.0, 59.0, 60.0):
            now = timestamp
            assert (
                await callback.async_pre_call_hook(
                    None, None, body, "anthropic_messages"
                )
                is body
            )

        async def hook_error(*_args):
            precondition_error()

        monkeypatch.setattr(callback, "_pre_call", hook_error)
        assert (
            await callback.async_pre_call_hook(None, None, body, "anthropic_messages")
            is body
        )

    with caplog.at_level("WARNING", logger="LiteLLM Proxy"):
        asyncio.run(run())
    warnings = [r.getMessage() for r in caplog.records if r.name == "LiteLLM Proxy"]
    assert len(warnings) == 3
    assert sum("route_precondition_error" in msg for msg in warnings) == 2
    assert sum("hook_error" in msg for msg in warnings) == 1
    assert all("synthetic-private" not in msg for msg in warnings)
    assert callback.counters.get("route_precondition_error") == 4
    assert callback.counters.get("hook_error") == 1
    assert callback.counters.get("unverified_alias_passthrough") == 5


@pytest.mark.parametrize("tenant", ["", "not:a-tenant", "réseau", "x" * 129, 1, None])
def test_invalid_default_tenant_config_is_rejected(modules, tenant):
    adapter, _ = modules
    with pytest.raises((TypeError, ValueError), match="default_tenant"):
        adapter.AdapterConfig.from_mapping(
            {"key_file": "/fixture/key", "default_tenant": tenant}
        )


@pytest.mark.parametrize(
    ("default", "metadata", "missing", "expected"),
    [
        ("default-tenant", {}, None, "default-tenant"),
        ("default-tenant", None, None, "default-tenant"),
        ("default-tenant", {"tenant_id": "explicit"}, None, "explicit"),
        (None, {}, None, None),
        ("default-tenant", {"tenant_id": None}, None, None),
        ("default-tenant", {"tenant_id": ""}, None, None),
        ("default-tenant", {"tenant_id": 1}, None, None),
        ("default-tenant", {}, "user_id", None),
    ],
)
def test_default_tenant_applies_only_to_missing_metadata(
    modules, proxy_case, monkeypatch, default, metadata, missing, expected
):
    adapter, _ = modules
    cb, wire, setup = proxy_case
    case = keyword_case(wire)
    body = snapshot_hook_body(case["input"]["body"])
    config = {"service_url": cb.config.service_url, "key_file": cb.config.key_file}
    if default is not None:
        config["default_tenant"] = default
    monkeypatch.setattr(cb, "_config", adapter.AdapterConfig.from_mapping(config))

    async def run():
        token = await setup(case)
        token.metadata = metadata
        if missing:
            setattr(token, missing, None)
        try:
            result = await cb.async_pre_call_hook(
                token, None, body, "anthropic_messages"
            )
            if expected is None:
                assert result is body
                assert wire.routes == []
                assert cb.counters.get("route_precondition_error") == 1
            else:
                assert result["model"] == "route-small"
                [route] = wire.routes
                assert route["identity"]["tenant"] == expected
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize("rotation", ["mtime", "size", "inode"])
def test_signing_cache_reloads_rotated_key(modules, tmp_path, monkeypatch, rotation):
    adapter, _ = modules
    path = tmp_path / "hmac"
    path.write_bytes(b"old\n")
    callback = adapter.RouterAdapter(
        adapter.AdapterConfig("http://127.0.0.1", str(path)), wall_clock_ms=lambda: NOW
    )
    request_path, body = "/v1/route", b"{}"

    def signature():
        return callback._signed_headers(request_path, body)["x-router-sig"]

    def expected(key):
        return hmac.digest(
            key, f"{NOW}\nPOST\n{request_path}\n".encode() + body, "sha256"
        ).hex()

    assert signature() == expected(b"old")
    with monkeypatch.context() as patch:

        def unexpected_open(*_args):
            pytest.fail("unchanged key file was reopened")

        patch.setattr(adapter, "open", unexpected_open, raising=False)
        assert signature() == expected(b"old")

    before = path.stat()
    new_key = b"different-size" if rotation == "size" else b"new"
    if rotation == "inode":
        replacement = tmp_path / "replacement"
        replacement.write_bytes(new_key + b"\n")
        os.utime(replacement, ns=(before.st_atime_ns, before.st_mtime_ns))
        replacement.replace(path)
    else:
        path.write_bytes(new_key + b"\n")
        mtime = (
            before.st_mtime_ns + 1_000_000
            if rotation == "mtime"
            else before.st_mtime_ns
        )
        os.utime(path, ns=(before.st_atime_ns, mtime))
    assert signature() == expected(new_key)

    path.unlink()
    with pytest.raises(FileNotFoundError):
        signature()
    path.write_bytes(b"\n")
    with pytest.raises(adapter.ServiceFault, match="empty HMAC key file"):
        signature()


@pytest.mark.parametrize(
    "config",
    [
        {"default_group": None},
        {"default_group": ""},
        {"default_group": "é" * 129},
        {"routed_aliases": None},
        {"routed_aliases": "router/auto"},
        {"routed_aliases": ["bad name"]},
        {"routed_aliases": [1]},
        {"stream_success_groups": None},
        {"stream_success_groups": "route-big"},
        {"stream_success_groups": ["route-big", ""]},
        {"stream_success_groups": [" "]},
        {"stream_success_groups": [42]},
    ],
)
def test_invalid_scope_and_group_config(modules, config):
    adapter, _ = modules
    with pytest.raises(
        (TypeError, ValueError),
        match="default_group|routed_aliases|stream_success_groups",
    ):
        adapter.AdapterConfig.from_mapping({"key_file": "fixture", **config})


@pytest.mark.parametrize("price", [0, 0.000001])
def test_compose_g0_checks_prices_for_configured_alias(modules, price):
    adapter, _ = modules
    startup = runpy.run_path(
        str(ADAPTER_DIR.parents[1] / "deploy/compose/litellm/start.py")
    )
    config = adapter.AdapterConfig(routed_aliases=("gateway/auto",))
    rows = [
        {
            "model_name": "gateway/auto",
            "litellm_params": {
                "input_cost_per_token": price,
                "output_cost_per_token": price,
            },
        }
    ]
    check = startup["routed_alias_prices"]
    if price == 0:
        with pytest.raises(AssertionError, match="gateway/auto"):
            check(config, rows, None)
    else:
        assert check(config, rows, None) == {"gateway/auto": [[price, price]]}


def test_litellm_child_key_matches_pinned_constant(modules):
    from litellm.constants import COMPLEXITY_ROUTER_CHILD_SESSION_ID_METADATA_KEY

    adapter, _ = modules
    assert (
        adapter._LITELLM_CHILD_SESSION_KEY
        == COMPLEXITY_ROUTER_CHILD_SESSION_ID_METADATA_KEY
    )


def test_configured_callback_order(modules, tmp_path, monkeypatch):
    import litellm

    _, proxy = modules
    monkeypatch.setattr(litellm, "callbacks", [proxy.model_max_budget_limiter])
    # Exercise the config-relative import path (LiteLLM loads this file with exec_module).
    (tmp_path / "router_adapter.py").write_bytes(
        (ADAPTER_DIR / "router_adapter.py").read_bytes()
    )
    (tmp_path / "later.py").write_text(
        "from litellm.integrations.custom_logger import CustomLogger\ncallback = CustomLogger()\n"
    )
    config = tmp_path / "config.yaml"
    config.write_text(
        "litellm_settings:\n  callbacks: [router_adapter.proxy_handler_instance, later.callback]\n"
    )
    asyncio.run(proxy.ProxyConfig().load_config(None, str(config)))
    order = [type(callback).__name__ for callback in litellm.callbacks]
    assert order[:3] == [
        type(proxy.model_max_budget_limiter).__name__,
        "RouterAdapter",
        "CustomLogger",
    ]
