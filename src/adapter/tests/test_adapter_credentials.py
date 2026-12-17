"""Exercise the adapter with the pinned proxy and synthetic HTTP boundaries."""

import asyncio

import pytest
from adapter_test_support import (
    close_proxy_callback,
    keyword_case,
    load,
)


@pytest.mark.parametrize(
    "scenario", ["primary", "fallback", "rejection", "adapter_error"]
)
def test_credential_scope_at_provider(
    scenario, proxy_case, modules, monkeypatch, proxy_loop
):
    import httpx
    import litellm

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = keyword_case(wire)
    expected = [("route-small", False, True, False)]
    if scenario == "fallback":
        wire.reply["fallbacks"] = [{"model": "route-big"}]
        wire.status = {"route-small": 529}
        expected = [
            ("route-small", True, False, True),
            ("route-big", False, True, False),
        ]
    elif scenario == "rejection":
        wire.reply["model"] = "missing-deployment"
        expected = [("alias", False, True, False)]
    elif scenario == "adapter_error":

        async def fail(*_args):
            raise RuntimeError("synthetic adapter error")

        monkeypatch.setattr(cb, "_post_route", fail)
        expected = [("alias", False, True, False)]

    async def run():
        await setup(
            case, credential_group="route-small" if scenario == "fallback" else None
        )
        monkeypatch.setattr(
            proxy, "general_settings", {"forward_llm_provider_auth_headers": True}
        )
        monkeypatch.setattr(litellm, "callbacks", [cb])
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            try:
                response = await client.post(
                    "/v1/messages",
                    json=case["input"]["body"],
                    headers={
                        "Authorization": "Bearer sk-ant-oat-TEST",
                        "x-api-key": "fixture-client-api-key",
                        "x-litellm-api-key": "fixture-virtual-key",
                        "anthropic-beta": "oauth-2025-04-20",
                    },
                )
                assert response.status_code == 200
                assert wire.provider_credentials == expected
            finally:
                await close_proxy_callback(cb)

    proxy_loop.run(run())


@pytest.mark.parametrize("scope", [None, "none", "unknown"])
@pytest.mark.parametrize(
    "authorization", ["Bearer fixture-work-token", "Basic fixture-token"]
)
def test_credential_scope_keeps_other_headers(scope, authorization, modules):
    adapter, _ = modules
    callback = adapter.proxy_handler_instance
    headers = {
        "AUTHORIZATION": authorization,
        "X-API-KEY": "fixture-client-api-key",
        "Anthropic-Beta": "oauth-2025-04-20, fixture-other-beta",
        "X-LiteLLM-API-Key": "fixture-virtual-key",
    }
    scoped = {"custom_llm_provider": "anthropic", "extra_headers": headers}
    opaque = {"custom_llm_provider": "vertex_ai"}
    request = {
        "proxy_server_request": {},
        "model_info": {"client_credential": scope},
        "headers": headers,
        "extra_headers": headers,
        "provider_specific_header": [scoped, opaque],
        "api_key": "fixture-client-api-key",
    }
    result = asyncio.run(
        callback.async_pre_call_deployment_hook(request, "anthropic_messages")
    )
    remaining = {
        "Anthropic-Beta": "fixture-other-beta",
        "X-LiteLLM-API-Key": "fixture-virtual-key",
    }
    assert result["headers"] == result["extra_headers"] == remaining
    assert result["provider_specific_header"] == [
        {**scoped, "extra_headers": remaining},
        opaque,
    ]
    assert (
        asyncio.run(
            callback.async_pre_call_deployment_hook(
                {**request, "provider_specific_header": opaque}, "anthropic_messages"
            )
        )["provider_specific_header"]
        == opaque
    )
    assert "api_key" not in result
    assert request["headers"] is headers and len(headers) == 4


def test_credential_scope_preserves_only_configured_auth_headers(
    proxy_case, modules, proxy_loop
):
    callback, _, setup = proxy_case
    _, proxy = modules
    configured = {
        "Authorization": "Bearer fixture-deployment-token",
        "X-Api-Key": "fixture-deployment-header-key",
    }

    async def run():
        await setup(load("route/keyword.json"), credential_headers=configured)
        deployment = proxy.llm_router.registry().deployment("route-small")
        trusted = {
            "AUTHORIZATION": configured["Authorization"],
            "x-api-KEY": configured["X-Api-Key"],
        }
        headers = {
            **trusted,
            "authorization": "Bearer fixture-client-token",
            "X-API-KEY": "fixture-client-api-key",
        }
        request = {
            "model": deployment.litellm_params.model,
            "model_info": deployment.model_info.model_dump(),
            "api_base": deployment.litellm_params.api_base,
            "api_key": "fixture-client-api-key",
            "headers": headers,
            "extra_headers": headers,
            "provider_specific_header": {
                "custom_llm_provider": "anthropic",
                "extra_headers": headers,
            },
            "proxy_server_request": {},
        }
        result = await callback.async_pre_call_deployment_hook(
            request, "anthropic_messages"
        )
        assert result["extra_headers"] == trusted
        assert (
            result["headers"]
            == result["provider_specific_header"]["extra_headers"]
            == {}
        )
        assert result["api_key"] == deployment.litellm_params.api_key

    proxy_loop.run(run())


@pytest.mark.parametrize("destination_field", ["api_base", "base_url"])
def test_client_credentials_do_not_follow_a_destination_override(
    destination_field, proxy_case, modules, proxy_loop
):
    callback, _, setup = proxy_case
    _, proxy = modules

    async def run():
        await setup(load("route/keyword.json"), credential_group="route-small")
        deployment = proxy.llm_router.registry().deployment("route-small")
        request = {
            "model": deployment.litellm_params.model,
            "model_info": deployment.model_info.model_dump(),
            "api_base": deployment.litellm_params.api_base,
            "api_key": "fixture-client-api-key",
            "headers": {"Authorization": "Bearer sk-ant-oat-TEST"},
            "proxy_server_request": {},
        }
        request[destination_field] = "https://fixture.invalid"
        result = await callback.async_pre_call_deployment_hook(
            request, "anthropic_messages"
        )
        assert "api_key" not in result
        assert not result["headers"]

    proxy_loop.run(run())
