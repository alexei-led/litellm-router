"""Test-only callback; no production policy or wire authentication."""

import asyncio
from time import perf_counter
from typing import Any

import httpx
from litellm.integrations.custom_logger import CustomLogger

ALIAS = "router/auto"
ROUTE_TIMEOUT = 0.420


class InjectedFault(Exception):
    pass


class Adapter(CustomLogger):
    mode = "caught"
    route_url = ""
    unverified_alias_passthrough = 0
    route_calls = 0
    route_ms = 0.0
    fault = ""

    def __init__(self) -> None:
        super().__init__()
        self.client = httpx.AsyncClient(trust_env=False)

    async def async_pre_call_hook(
        self, user_api_key_dict: Any, cache: Any, data: dict[str, Any], call_type: str
    ) -> dict[str, Any]:
        if call_type != "anthropic_messages" or data["model"] != ALIAS:
            return data
        if self.mode == "escaped":
            raise InjectedFault("E10 escaped pre-call fault")
        try:
            if self.mode == "caught":
                raise InjectedFault("E10 caught pre-call fault")
            projection = {"requested_model": data["model"]}
            self.route_calls += 1
            start = perf_counter()
            try:
                # Bound the whole POST, not each individual HTTP phase.
                async with asyncio.timeout(ROUTE_TIMEOUT):
                    reply = await self.client.post(self.route_url, json=projection)
                    reply.raise_for_status()
            finally:
                self.route_ms = (perf_counter() - start) * 1000
            raise AssertionError("Expected a route failure, not an apply")
        except (InjectedFault, TimeoutError, httpx.HTTPError) as exc:
            self.fault = type(exc).__name__
            if isinstance(exc, httpx.HTTPStatusError):
                self.fault += f":{exc.response.status_code}"
            self.unverified_alias_passthrough += 1
            return data


adapter = Adapter()
