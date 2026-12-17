"""Run the pinned proxy and check its live configuration before serving."""

import json
import os
from contextlib import asynccontextmanager
from copy import deepcopy
from importlib.metadata import version
from pathlib import Path
from tempfile import TemporaryDirectory

import litellm
import uvicorn
import yaml
from litellm.proxy import proxy_server as proxy
from litellm.proxy.auth.auth_checks import is_model_cost_zero
from litellm.proxy.litellm_pre_call_utils import ROUTER_SCHEDULED_ROUTE_TYPES


def routed_alias_prices(config, model_list, router):
    aliases = {}
    for entry in model_list:
        name = entry["model_name"]
        if config.routes_alias(name):
            prices = [
                entry["litellm_params"][f"{p}_cost_per_token"]
                for p in ("input", "output")
            ]
            assert all(price > 0 for price in prices) and not is_model_cost_zero(
                name, router
            ), name
            aliases.setdefault(name, []).append(prices)
    assert aliases
    if config.routed_aliases is not None:
        assert aliases.keys() == set(config.routed_aliases), (
            "Configured aliases missing from LiteLLM"
        )
    return aliases


@asynccontextmanager
async def lifespan(app):
    # Inspect the running configuration, not a second import in docker exec.
    async with proxy.proxy_startup_event(app) as state:
        if not os.getenv("CONFORMANCE_LITELLM_MAIN"):
            assert version("litellm") == os.getenv("LITELLM_TEST_VERSION", "1.109.0")
        if os.getenv("ROUTER_CONFORMANCE") == "routed":
            from harness import install_adapter_probe

            install_adapter_probe()
        assert not proxy.premium_user
        from router_adapter import AdapterConfig, default_config_path

        aliases = routed_alias_prices(
            AdapterConfig.from_file(default_config_path()),
            proxy.llm_model_list,
            proxy.llm_router,
        )
        print(
            "G0 startup "
            + json.dumps(
                {
                    "version": version("litellm"),
                    "premium": proxy.premium_user,
                    "callbacks": [
                        f"{type(cb).__module__}.{type(cb).__name__}"
                        for cb in litellm.callbacks
                    ],
                    "prices": aliases,
                    "default_priority": proxy.llm_router.default_priority,
                    "scheduled_route_types": sorted(ROUTER_SCHEDULED_ROUTE_TYPES),
                    "custom_auth_run_common_checks": proxy.general_settings.get(
                        "custom_auth_run_common_checks"
                    ),
                }
            ),
            flush=True,
        )
        yield state


def conformance_config(mode):
    config = yaml.safe_load(Path(os.environ["CONFIG_FILE_PATH"]).read_text())
    config["general_settings"]["forward_llm_provider_auth_headers"] = True
    claude = next(
        row for row in config["model_list"] if row["model_name"] == "route-small"
    )
    claude["model_info"]["client_credential"] = "anthropic"
    callbacks = config["litellm_settings"]["callbacks"]
    if mode == "control":
        callbacks.remove("router_adapter.proxy_handler_instance")
    else:
        callbacks.append("harness.stream_probe")
        # Make the order test distinguish subscriber position from execution order.
        config["guardrails"].reverse()
        defaults = config.setdefault("router_settings", {}).setdefault(
            "default_litellm_params", {}
        )
        defaults["metadata"] = {
            "fixture_replay_overlap": "default",
            "fixture_replay_default": "injected",
        }
    for alias, target in {
        "router/auto-cost": "router/auto",
        "router/auto-balanced": "router/auto",
        "router/auto-quality": "router/auto",
        "router/pin-medium": "route-other",
    }.items():
        entry = deepcopy(
            next(row for row in config["model_list"] if row["model_name"] == target)
        )
        entry["model_name"] = alias
        entry["model_info"] = (
            {**entry["model_info"], "id": alias}
            if target == "router/auto"
            else {"id": alias}
        )
        config["model_list"].append(entry)
    config["model_list"].append(
        {
            "model_name": "router/conformance-openai",
            "litellm_params": {
                "model": "openai/gpt-6-luna",
                "api_base": "http://fake-provider:8000/O/v1",
                "api_key": "fake-provider-placeholder",
                "input_cost_per_token": 0.000001,
                "output_cost_per_token": 0.000002,
            },
            "model_info": {"id": "conformance-openai"},
        }
    )
    return config


def serve():
    proxy.app.router.lifespan_context = lifespan
    uvicorn.run(proxy.app, host=os.environ["PROXY_HOST"], port=4000, access_log=False)


if __name__ == "__main__":
    mode = os.getenv("ROUTER_CONFORMANCE")
    if mode in {"control", "routed"}:
        with TemporaryDirectory() as directory:
            config_path = Path(directory) / "config.yaml"
            config_path.write_text(yaml.safe_dump(conformance_config(mode)))
            os.environ["CONFIG_FILE_PATH"] = str(config_path)
            serve()
    else:
        serve()
