"""Synthetic effort decisions for the native Messages spike."""

from litellm.integrations.custom_logger import CustomLogger

ALIAS = "router/auto"
TARGET = "route-b"
LEVELS = ("none", "low", "medium", "high", "xhigh", "max")


class Adapter(CustomLogger):
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        if call_type != "anthropic_messages" or data.get("model") != ALIAS:
            return data

        # The synthetic prompt selects a catalog entry without a classifier or service.
        level = data["messages"][0]["content"]
        assert level in LEVELS
        data["model"] = TARGET
        if level == "none":
            data["thinking"] = {"type": "disabled"}
            del data["output_config"]["effort"]
        else:
            data["thinking"] = {"type": "adaptive"}
            data["output_config"]["effort"] = level
        return data


adapter = Adapter()
