"""Verify the effort beta at the pinned LiteLLM provider boundary."""

from copy import deepcopy
from types import SimpleNamespace

import pytest
from adapter_test_support import close_proxy_callback, load
from adapter_test_support import modules as modules
from adapter_test_support import proxy_case as proxy_case
from adapter_test_support import proxy_loop as proxy_loop
from test_fixtures_load import example

BETA = "mid-conversation-output-config-2026-07-01"


@pytest.mark.parametrize(
    ("model", "thinking", "enabled", "stream", "next_effort"),
    [
        ("anthropic/claude-haiku-5-5", {"type": "adaptive"}, True, False, "high"),
        ("anthropic/claude-sonnet-5-5", None, True, False, "high"),
        *(
            ("anthropic/claude-opus-5-5", None, True, stream, effort)
            for stream in (False, True)
            for effort in ("low", "medium", "high", "xhigh", "max")
        ),
        ("anthropic/claude-haiku-5-5", {"type": "disabled"}, False, False, "high"),
        (
            "anthropic/claude-sonnet-5-5",
            {"type": "between_tools"},
            False,
            False,
            "high",
        ),
        ("anthropic/synthetic-adaptive", None, False, False, "high"),
    ],
)
def test_effort_messages_arrive_at_native_transport(
    model, thinking, enabled, stream, next_effort, modules, proxy_case, proxy_loop
):
    import httpx

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = load("route/new-ask.json")
    body = deepcopy(case["input"]["body"])
    body["output_config"] = {"effort": "medium"}
    if stream:
        body["stream"] = True
        wire.stream_provider = True
    if thinking is not None:
        body["thinking"] = thinking
    reply = example(case["expect"]["reply"])
    assert isinstance(reply, dict)
    fallback = enabled and model == "anthropic/claude-opus-5-5"
    if fallback:
        reply["fallbacks"] = [{"model": "route-big"}]
        wire.status["route-small"] = 500
    first_effort = "high" if next_effort == "low" else "low"
    expected_thinking = {"type": "adaptive"}
    thinking_patch = {"op": "set", "path": "/thinking", "value": expected_thinking}
    if next_effort == "xhigh":
        thinking_patch = {"op": "set", "path": "/thinking/type", "value": "adaptive"}
    elif next_effort == "max":
        expected_thinking["display"] = "summarized"
    if enabled:
        reply["patch"] = [thinking_patch] if fallback else []
        reply["effort_messages"] = [{"before": 1, "effort": first_effort}]
    wire.reply = reply

    async def run():
        await setup(
            case,
            deployment_params={
                group: {"model": model} for group in ("route-small", "route-big")
            },
            deployment_info={
                group: {"router_effort_beta": True}
                for group in ("route-small", "route-big")
            },
        )
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            try:
                headers = {
                    **case["input"]["headers"],
                    "anthropic-beta": "prompt-caching-scope-2026-01-05",
                }
                response = await client.post("/v1/messages", json=body, headers=headers)
                assert response.status_code == 200, response.text
                assert wire.provider[-1][0] == (
                    "route-big" if fallback else "route-small"
                )
                projection = wire.routes[-1]["request"]
                assert (
                    "route-small" in projection.get("effort_beta_models", [])
                ) is enabled
                if not enabled:
                    assert wire.provider[-1][1]["output_config"]["effort"] == "low"
                    assert BETA not in wire.provider_betas[-1]
                    return

                first = wire.provider[-1][1]
                control = {
                    "role": "system",
                    "content": [],
                    "output_config": {"effort": first_effort},
                }
                assert first["messages"] == body["messages"] + [control]
                assert {BETA, "prompt-caching-scope-2026-01-05"} <= wire.provider_betas[
                    -1
                ]
                assert first["output_config"] == body["output_config"]

                reply["effort_messages"] = [
                    {"before": 1, "effort": first_effort},
                    {"before": 3, "effort": next_effort},
                ]
                body["messages"] += [
                    {"role": "assistant", "content": "fixture response"},
                    {"role": "user", "content": "Now explain the tradeoff."},
                ]
                response = await client.post("/v1/messages", json=body, headers=headers)
                assert response.status_code == 200, response.text
                if stream:
                    assert "event: message_stop" in response.text
                second = wire.provider[-1][1]
                next_control = {**control, "output_config": {"effort": next_effort}}
                assert second["messages"] == first["messages"] + body["messages"][
                    1:
                ] + [next_control]
                assert second["output_config"] == first["output_config"]
                assert BETA in wire.provider_betas[-1]
                if fallback:
                    assert first["thinking"] == second["thinking"] == expected_thinking
                    assert [group for group, _ in wire.provider] == [
                        "route-small",
                        "route-big",
                    ] * 2
                    for primary, secondary in ((0, 1), (2, 3)):
                        assert wire.provider[primary][1] == wire.provider[secondary][1]
                        assert (
                            wire.provider_betas[primary]
                            == wire.provider_betas[secondary]
                        )
                assert all(
                    "output_config" not in m
                    for m in wire.routes[-1]["request"]["messages"]
                )
            finally:
                await close_proxy_callback(cb)

    proxy_loop.run(run())


@pytest.mark.parametrize(
    "fault",
    [
        "unverified_relay",
        "thinking_patch",
        "credential_default",
        "stateless",
        "unverified_fallback",
        "restricted_target",
        "restricted_fallback",
        "router_headers",
        "deployment_headers",
    ],
)
def test_guard_rejects_unverified_effort_control(
    fault, modules, proxy_case, proxy_loop
):
    import httpx

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = load("route/new-ask.json")
    reply = example(case["expect"]["reply"])
    assert isinstance(reply, dict)
    reply["effort_messages"] = [{"before": 1, "effort": "low"}]
    reply["patch"] = (
        [{"op": "set", "path": "/thinking/type", "value": "disabled"}]
        if fault == "thinking_patch"
        else []
    )
    uses_fallback = fault in ("unverified_fallback", "restricted_fallback")
    if uses_fallback:
        reply["fallbacks"] = [{"model": "route-big"}]
    wire.reply = reply
    deployment_info = {
        "route-small": {"router_effort_beta": fault != "unverified_relay"},
        "route-big": {"router_effort_beta": fault != "unverified_fallback"},
    }
    if fault.startswith("restricted_"):
        group = "route-big" if uses_fallback else "route-small"
        deployment_info[group]["reasoning_effort_levels"] = ["medium"]
    configured_beta = "prompt-caching-scope-2026-01-05"
    configured_headers = {"anthropic-beta": configured_beta}
    defaults = {
        "credential_default": {"litellm_credential_name": "synthetic-opaque"},
        "router_headers": {"headers": configured_headers},
    }.get(fault, {})
    deployment_headers = (
        {"headers": configured_headers} if fault == "deployment_headers" else {}
    )
    deployments = {
        "route-small": {"model": "anthropic/claude-haiku-5-5", **deployment_headers},
        "route-big": {"model": "anthropic/claude-haiku-5-5"},
        "router/auto": deployment_headers,
    }

    async def run():
        await setup(
            case,
            deployment_params=deployments,
            deployment_info=deployment_info,
            default_litellm_params=defaults,
        )
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            try:
                raw = case["input"]
                headers = {} if fault == "stateless" else raw["headers"]
                body = {
                    **raw["body"],
                    "thinking": {"type": "adaptive"},
                    "output_config": {"effort": "medium"},
                }
                result = await client.post("/v1/messages", json=body, headers=headers)
                assert result.status_code == 200, result.text
                assert [group for group, _ in wire.provider] == ["alias"]
                assert BETA not in wire.provider_betas[-1]
                if fault in ("router_headers", "deployment_headers"):
                    assert configured_beta in wire.provider_betas[-1]
                    assert "route-small" not in wire.routes[-1]["request"].get(
                        "effort_beta_models", []
                    )
                captured = wire.provider[-1][1]
                for key in ("messages", "thinking", "output_config"):
                    assert captured[key] == body[key]
                await cb.drain()
                assert [event["reject_check"] for _, event in wire.events] == [
                    7 if uses_fallback else 6
                ]
            finally:
                await close_proxy_callback(cb)

    proxy_loop.run(run())


@pytest.mark.parametrize(
    ("variant", "eligible"),
    [
        ("direct", True),
        ("trailing_slash", True),
        ("deployment_display", True),
        ("router_display", True),
        ("unsupported_display", False),
        ("mixed_provider", False),
        ("empty_base_override", False),
        ("custom_endpoint", False),
    ],
)
def test_native_effort_direct_destination(variant, eligible, modules, monkeypatch):
    adapter, proxy = modules
    bases = {
        "trailing_slash": "https://api.anthropic.com/",
        "custom_endpoint": "https://api.anthropic.com/custom/",
    }
    thinking = {
        "deployment_display": {"type": "adaptive", "display": "omitted"},
        "unsupported_display": {"type": "adaptive", "display": "updates"},
    }
    params = {
        "model": "anthropic/claude-haiku-5-5",
        "api_base": bases.get(variant, "https://api.anthropic.com"),
        "thinking": thinking.get(variant),
    }
    deployments = [{"litellm_params": params}]
    if variant == "mixed_provider":
        deployments.append(
            {"litellm_params": {**params, "custom_llm_provider": "openai"}}
        )
    defaults = {
        "empty_base_override": {"api_base": ""},
        "router_display": {"thinking": {"type": "adaptive", "display": "summarized"}},
    }
    registry = SimpleNamespace(deployments=lambda **_kwargs: deployments)
    monkeypatch.setattr(proxy, "llm_router", SimpleNamespace(registry=lambda: registry))
    monkeypatch.setattr(
        adapter,
        "_router_defaults",
        lambda _router: defaults.get(variant, {}),
    )
    body = {"messages": [{"role": "user", "content": "OK"}]}
    groups = adapter.RouterAdapter._effort_beta_models(
        body, SimpleNamespace(team_id=None), ["haiku"]
    )
    assert groups == (["haiku"] if eligible else [])
