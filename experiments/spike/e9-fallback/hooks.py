"""Synthetic auth and hook fixtures for E9; not a production adapter."""

from collections.abc import Mapping
from copy import deepcopy
from typing import Any

from fastapi import HTTPException, Request
from litellm.integrations.custom_logger import CustomLogger
from litellm.proxy._types import UserAPIKeyAuth
from litellm.types.utils import CallTypes

ALIAS = "router/auto"
PRIMARY = "route-b"
FALLBACK = "route-c"
THINKING = {"type": "adaptive"}
OUTPUT_CONFIG = {"effort": "high"}


async def fixture_auth(request: Request, api_key: str) -> UserAPIKeyAuth:
    teams = {"e9-t1": [ALIAS], "e9-t2": [ALIAS, PRIMARY, FALLBACK]}
    if api_key not in teams:
        raise HTTPException(status_code=401)
    if (await request.json()).get("model") not in teams[api_key]:
        raise HTTPException(status_code=403)
    return UserAPIKeyAuth(user_id=api_key, team_id=api_key, models=teams[api_key])


class Adapter(CustomLogger):
    def __init__(self) -> None:
        super().__init__()
        self.events: list[dict[str, Any]] = []

    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        self.events.append(
            {"hook": "pre", "model": data.get("model"), "call_type": call_type}
        )
        if (
            call_type == "anthropic_messages"
            and data.get("model") == ALIAS
            and user_api_key_dict.team_id == "e9-t2"
        ):
            data["model"] = PRIMARY
            data["thinking"] = THINKING.copy()
            data["output_config"] = OUTPUT_CONFIG.copy()
            data["fallbacks"] = [{"model": FALLBACK}]
        return data

    async def async_post_call_failure_deployment_hook(
        self,
        request_data: Mapping[str, Any],
        exception: Exception,
        call_type: CallTypes | None,
        fallback_depth: int | None = None,
    ) -> None:
        # Log only the attribution and effort fields; the hook also sees credentials and internal objects.
        fields = (
            "model",
            "fallback_depth",
            "thinking",
            "output_config",
            "fallbacks",
            "model_info",
        )
        snapshot = {key: request_data[key] for key in fields if key in request_data}
        for key in ("metadata", "litellm_metadata"):
            if isinstance(metadata := request_data.get(key), Mapping):
                snapshot[key] = {
                    field: metadata[field]
                    for field in (
                        "model_group",
                        "model_group_alias",
                        "deployment",
                        "model_info",
                        "attempted_fallbacks",
                    )
                    if field in metadata
                }
        self.events.append(
            {
                "hook": "deployment_failure",
                "call_type": call_type,
                "fallback_depth": fallback_depth,
                "exception_class": type(exception).__name__,
                "status": getattr(exception, "status_code", None),
                "exception_response_status": getattr(
                    getattr(exception, "response", None), "status_code", None
                ),
                "exception_context_status": getattr(
                    exception.__context__, "status_code", None
                ),
                "request_data_keys": sorted(request_data),
                "request_data": deepcopy(snapshot),
            }
        )


adapter = Adapter()
