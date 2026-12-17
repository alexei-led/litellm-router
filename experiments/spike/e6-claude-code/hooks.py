"""E6 surrogate for the route decision; not the production adapter."""

from litellm.integrations.custom_logger import CustomLogger

ALIAS = "router/auto"
TARGET = "route-b"
FIRST = "E6 baseline: reply with the mock response."
SECOND = "E6 rewrite: reply with the mock response."


class Adapter(CustomLogger):
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        if call_type != "anthropic_messages" or data.get("model") != ALIAS:
            return data
        last = data["messages"][-1]["content"]
        if any(
            block.get("type") == "text" and block.get("text") == SECOND
            for block in last
        ):
            data["output_config"] = {
                **(data.get("output_config") or {}),
                "effort": "low",
            }
            data["model"] = TARGET
        return data


adapter = Adapter()
