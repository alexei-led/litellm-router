"""Local-only callback stubs for the E4 run."""

from litellm.integrations.custom_guardrail import CustomGuardrail
from litellm.integrations.custom_logger import CustomLogger
from litellm.proxy.utils import check_and_merge_model_level_guardrails

BETA_HEADER = "anthropic-beta"
ALLOWED = "fine-grained-tool-streaming-2025-05-14"
DENIED = "token-efficient-tools-2025-02-19"
TARGET = "route-b"


def scoped_headers(data):
    scopes = data.get("provider_specific_header", [])
    if isinstance(scopes, dict):
        scopes = [scopes]
    return [scope["extra_headers"] for scope in scopes]


def trace(name, data, call_type):
    beta = next(
        (
            headers[BETA_HEADER]
            for headers in scoped_headers(data)
            if BETA_HEADER in headers
        ),
        None,
    )
    raw_beta = data.get("secret_fields", {}).get("raw_headers", {}).get(BETA_HEADER)
    print(
        f"E4 {name} {call_type} model={data['model']} beta={beta} raw_beta={raw_beta}",
        flush=True,
    )


class Adapter(CustomLogger):
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        trace("adapter", data, call_type)
        if call_type != "anthropic_messages" or not data["model"].startswith("router/"):
            return data

        from litellm.proxy.proxy_server import llm_router

        return check_and_merge_model_level_guardrails(
            {**data, "model": TARGET}, llm_router, trust_client_model_info=False
        )


class GatewayHookStub(CustomLogger):
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        trace("gateway-hook-stub", data, call_type)
        if data["model"] == TARGET:
            for headers in scoped_headers(data):
                value = headers.pop(BETA_HEADER, "")
                if ALLOWED in {flag.strip() for flag in value.split(",")}:
                    headers[BETA_HEADER] = ALLOWED
        return data


class TraceGuardrail(CustomGuardrail):
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        trace(self.guardrail_name, data, call_type)


adapter = Adapter()
gateway_hook_stub = GatewayHookStub()
