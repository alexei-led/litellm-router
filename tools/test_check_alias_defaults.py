"""G0.8 checks the complete gateway and catalog inputs without starting services."""

import json
import shutil
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[1]
ALIAS = "router/auto-balanced"
TERRA = "gpt-6.1-terra"
HAIKU = "claude-haiku-5-5"


def run_check(config: Path, catalogs: Path) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [
            sys.executable,
            "-I",
            str(ROOT / "tools/check-alias-defaults.py"),
            "--litellm-config",
            str(config),
            "--catalog-dir",
            str(catalogs),
        ],
        capture_output=True,
        text=True,
        check=False,
        timeout=10,
    )


@pytest.fixture
def gateway(tmp_path):
    catalog_dir = tmp_path / "catalogs"
    catalog_dir.mkdir()
    config = tmp_path / "litellm.yaml"

    def add_tenant(filename, target, alias=ALIAS, other_defaults=None):
        (catalog_dir / f"{filename}.json").write_text(
            json.dumps(
                {
                    "aliasDefaults": {**(other_defaults or {}), alias: target},
                    "models": {
                        "terra": {"gateway_model": TERRA},
                        "haiku": {"gateway_model": HAIKU},
                    },
                }
            ),
            encoding="utf-8",
        )

    terra = {"model": f"openai/{TERRA}"}
    haiku = {"model": f"anthropic/{HAIKU}"}
    model_list = [
        {"model_name": TERRA, "litellm_params": terra},
        {"model_name": HAIKU, "litellm_params": haiku},
        {"model_name": ALIAS, "litellm_params": terra},
    ]
    data = {"model_list": model_list}

    def run():
        config.write_text(yaml.safe_dump(data), encoding="utf-8")
        return run_check(config, catalog_dir)

    return add_tenant, data, run


@pytest.mark.parametrize("matched", [True, False])
def test_alias_requires_its_tenants_default(gateway, matched):
    add, data, run = gateway
    add("tenant%2Fterra", TERRA)
    if not matched:
        data["model_list"][-1]["litellm_params"] = data["model_list"][1][
            "litellm_params"
        ]
    result = run()
    if matched:
        assert result.returncode == 0, result.stderr
        assert "1 tenant/alias pairs" in result.stdout
    else:
        assert result.returncode == 1
        for value in (ALIAS, "tenant/terra", TERRA, f"anthropic/{HAIKU}"):
            assert value in result.stderr


@pytest.mark.parametrize("matched", [True, False])
def test_checks_later_aliases_in_the_same_tenant(gateway, matched):
    add, data, run = gateway
    add("tenant-a", TERRA, other_defaults={"router/auto": TERRA})
    matching = data["model_list"][0]["litellm_params"]
    data["model_list"].append({"model_name": "router/auto", "litellm_params": matching})
    if not matched:
        data["model_list"][2]["litellm_params"] = data["model_list"][1][
            "litellm_params"
        ]
    result = run()
    if matched:
        assert result.returncode == 0, result.stderr
        assert "2 tenant/alias pairs" in result.stdout
    else:
        assert result.returncode == 1
        assert (
            ALIAS in result.stderr
            and TERRA in result.stderr
            and "tenant-a" in result.stderr
        )


@pytest.mark.parametrize(
    "share", ["same-target", "different-targets", "distinct-aliases"]
)
def test_shared_alias_requires_one_target_group(gateway, share):
    add, data, run = gateway
    add("tenant-a", TERRA)
    if share == "same-target":
        add("tenant-b", TERRA)
    elif share == "different-targets":
        add("tenant-b", HAIKU)
        # Even identical upstream model/provider settings cannot make two target group names one.
        data["model_list"][1]["litellm_params"] = data["model_list"][0][
            "litellm_params"
        ]
    else:
        other = "router/tenant-b/auto-balanced"
        add("tenant-b", HAIKU, alias=other)
        data["model_list"].append(
            {
                "model_name": other,
                "litellm_params": data["model_list"][1]["litellm_params"],
            }
        )
    result = run()
    if share == "different-targets":
        assert result.returncode == 1
        for value in (
            ALIAS,
            "tenant-a",
            "tenant-b",
            TERRA,
            HAIKU,
            "use distinct routed aliases",
        ):
            assert value in result.stderr
    else:
        assert result.returncode == 0, result.stderr
        assert "2 tenant/alias pairs" in result.stdout


@pytest.mark.parametrize(
    "extra",
    [
        {"custom_llm_provider": "azure"},
        {"api_base": "https://example.invalid/private-endpoint"},
        {"use_litellm_proxy": True},
        {"base_url": "https://example.invalid/private-endpoint"},
        {"deployment_id": "different-azure-deployment"},
        {"model_id": "different-bedrock-profile"},
        {"aws_bedrock_runtime_endpoint": "https://example.invalid/private-endpoint"},
    ],
)
@pytest.mark.parametrize("position", [0, -1])
def test_checks_every_deployment_and_never_dumps_params(gateway, extra, position):
    add, data, run = gateway
    add("tenant-a", TERRA)
    rows = data["model_list"]
    rows.insert(
        len(rows) if position == -1 else position,
        {
            "model_name": ALIAS,
            "litellm_params": {
                "model": f"openai/{TERRA}",
                "api_key": "never-print-this",
                **extra,
            },
        },
    )
    result = run()
    assert result.returncode == 1
    assert "model/provider settings must match" in result.stderr
    assert (
        ALIAS in result.stderr
        and TERRA in result.stderr
        and "tenant-a" in result.stderr
    )
    assert "never-print-this" not in result.stderr
    assert "private-endpoint" not in result.stderr


@pytest.mark.parametrize(
    "overrides",
    [
        {
            "base_url": "https://endpoint.example.invalid",
            "deployment_id": "azure-deployment",
        },
        {
            "aws_bedrock_runtime_endpoint": "https://endpoint.example.invalid",
            "model_id": "bedrock-profile",
        },
    ],
)
def test_matching_provider_overrides_and_optional_proxy_default_pass(
    gateway, overrides
):
    add, data, run = gateway
    add("tenant-a", TERRA)
    target, _, alias = data["model_list"]
    target["litellm_params"].update(overrides)
    alias["litellm_params"] = {
        **target["litellm_params"],
        "use_litellm_proxy": False,
        "input_cost_per_token": 0.001,
    }
    result = run()
    assert result.returncode == 0, result.stderr


@pytest.mark.parametrize(
    "model", ["auto_router/complexity_router", "os.environ/ROUTED_MODEL", "openai/*"]
)
def test_requires_concrete_provider_model(gateway, model):
    add, data, run = gateway
    add("tenant-a", TERRA)
    target, _, alias = data["model_list"]
    target["litellm_params"] = {
        "model": model,
        "complexity_router_default_model": TERRA,
    }
    alias["litellm_params"] = {"model": model, "complexity_router_default_model": HAIKU}
    result = run()
    assert result.returncode == 1
    assert "use a concrete provider model" in result.stderr


def test_strategy_marker_cannot_hide_behind_endpoint_filter(gateway):
    add, data, run = gateway
    add("tenant-a", TERRA)
    data["model_list"].append(
        {
            "model_name": ALIAS,
            "litellm_params": {
                "model": "auto_router/complexity_router",
                "complexity_router_default_model": HAIKU,
            },
            "model_info": {
                "enforce_supported_endpoints": True,
                "supported_endpoints": "/v1/embeddings",
            },
        }
    )
    result = run()
    assert result.returncode == 1
    assert "use a concrete provider model" in result.stderr


@pytest.mark.parametrize(
    "endpoint", ["/v1/embeddings", " /OPENAI/V1/MESSAGES/ ", "/v1/chat/completions"]
)
def test_only_messages_eligible_target_deployments_count(gateway, endpoint):
    add, data, run = gateway
    add("tenant-a", TERRA)
    haiku = data["model_list"][1]["litellm_params"]
    data["model_list"][-1]["litellm_params"] = haiku
    data["model_list"].append(
        {
            "model_name": TERRA,
            "litellm_params": haiku,
            "model_info": {
                "enforce_supported_endpoints": True,
                "supported_endpoints": [endpoint],
            },
        }
    )
    result = run()
    if endpoint == "/v1/embeddings":
        assert result.returncode == 1
        assert "model/provider settings must match" in result.stderr
    else:
        assert result.returncode == 0, result.stderr


@pytest.mark.parametrize("group", [ALIAS, TERRA])
def test_requires_messages_eligible_deployments_in_both_groups(gateway, group):
    add, data, run = gateway
    add("tenant-a", TERRA)
    for row in data["model_list"]:
        if row["model_name"] == group:
            row["model_info"] = {
                "enforce_supported_endpoints": True,
                "supported_endpoints": "/v1/embeddings",
            }
    result = run()
    assert result.returncode == 1
    assert "no deployment eligible for Messages" in result.stderr
    assert (
        ALIAS in result.stderr
        and TERRA in result.stderr
        and "tenant-a" in result.stderr
    )


def test_quota_prices_and_unset_provider_settings_do_not_change_target(gateway):
    add, data, run = gateway
    add("tenant-a", TERRA)
    data["model_list"][-1]["litellm_params"] = {
        "model": f"openai/{TERRA}",
        "api_base": None,
        "custom_llm_provider": None,
        "litellm_credential_name": None,
        "use_litellm_proxy": None,
        "rpm": 20,
        "tpm": 1000,
        "rpd": 200,
        "tpd": 10000,
        "itpm": 500,
        "otpm": 500,
        "daily_reset_time": "00:00",
        "input_cost_per_token_flex": 0.25,
        "cache_creation_input_token_cost_above_1hr": 0.5,
    }
    result = run()
    assert result.returncode == 0, result.stderr


@pytest.mark.parametrize("enforce", [None, False, True])
def test_advisory_endpoints_do_not_exclude_an_alias_deployment(gateway, enforce):
    add, data, run = gateway
    add("tenant-a", TERRA)
    info = {"supported_endpoints": ["/v1/embeddings"]}
    if enforce is not None:
        info["enforce_supported_endpoints"] = enforce
    data["model_list"].append(
        {
            "model_name": ALIAS,
            "litellm_params": data["model_list"][1]["litellm_params"],
            "model_info": info,
        }
    )
    result = run()
    if enforce:
        assert result.returncode == 0, result.stderr
    else:
        assert result.returncode == 1
        assert "model/provider settings must match" in result.stderr


@pytest.mark.parametrize(
    "excluded", [{"blocked": True}, {"mode": "batch"}, {"blocked": False}]
)
def test_unavailable_target_deployments_do_not_match(gateway, excluded):
    add, data, run = gateway
    add("tenant-a", TERRA)
    azure = {"model": "azure/other"}
    data["model_list"][-1]["litellm_params"] = azure
    data["model_list"].append(
        {"model_name": TERRA, "litellm_params": azure, "model_info": excluded}
    )
    result = run()
    if excluded.get("blocked") is False:
        assert result.returncode == 0, result.stderr
    else:
        assert result.returncode == 1
        reason = (
            "batch deployments"
            if "mode" in excluded
            else "model/provider settings must match"
        )
        assert reason in result.stderr


@pytest.mark.parametrize("matching", [True, False])
@pytest.mark.parametrize(
    "model,info",
    [
        (f"openai/{TERRA}", {"supported_endpoints": ["/v1/messages"]}),
        (f"openai/{TERRA}", {"mode": "responses"}),
        ("azure_ai/test-deployment", {"base_model": "azure_ai/gpt-6.2-sol"}),
        ("azure/test-deployment", {"deferred_tools": "native"}),
        ("custom_openai/qa-deployment", {"supported_endpoints": ["/v1/responses"]}),
        (f"anthropic/{HAIKU}", {"deferred_tools": "drop"}),
        (f"openai/{TERRA}", {"default_reasoning_effort": "medium"}),
    ],
)
def test_model_info_that_selects_a_messages_protocol_must_match(
    gateway, model, info, matching
):
    add, data, run = gateway
    add("tenant-a", TERRA)
    data["model_list"][0]["litellm_params"]["model"] = model
    data["model_list"][-1]["model_info"] = info
    if matching:
        data["model_list"][0]["model_info"] = info
    result = run()
    if matching:
        assert result.returncode == 0, result.stderr
    else:
        assert result.returncode == 1
        assert "model/provider settings must match" in result.stderr


@pytest.mark.parametrize("empty", [True, False])
def test_empty_enforced_endpoints_differ_from_an_absent_declaration(gateway, empty):
    add, data, run = gateway
    add("tenant-a", TERRA)
    info: dict[str, object] = {"enforce_supported_endpoints": True}
    if empty:
        info["supported_endpoints"] = []
    data["model_list"][0]["model_info"] = info
    result = run()
    if empty:
        assert result.returncode == 1
        assert "no deployment eligible for Messages" in result.stderr
    else:
        assert result.returncode == 0, result.stderr


@pytest.mark.parametrize("missing", [ALIAS, TERRA])
def test_missing_deployment_fails(gateway, missing):
    add, data, run = gateway
    add("tenant-a", TERRA)
    data["model_list"] = [
        row for row in data["model_list"] if row["model_name"] != missing
    ]
    result = run()
    assert result.returncode == 1
    assert "missing from model_list" in result.stderr
    assert (
        ALIAS in result.stderr
        and TERRA in result.stderr
        and "tenant-a" in result.stderr
    )


@pytest.mark.parametrize(
    "override",
    [
        {"include": ["other.yaml"]},
        {"general_settings": {"store_model_in_db": True}},
        {"router_settings": {"model_group_alias": {ALIAS: HAIKU}}},
    ],
)
def test_rejects_unverified_model_resolution(gateway, override):
    add, data, run = gateway
    add("tenant-a", TERRA)
    data.update(override)
    result = run()
    assert result.returncode == 1
    assert result.stderr.startswith("G0.8:")


def test_no_tenant_catalogs_cannot_pass(gateway):
    _, _, run = gateway
    result = run()
    assert result.returncode == 1
    assert "no tenant catalogs" in result.stderr


@pytest.mark.parametrize(
    "value", ["[never-print-this", "!!int never-print-this", "!!bool never-print-this"]
)
def test_malformed_yaml_does_not_print_input(tmp_path, value):
    config = tmp_path / "litellm.yaml"
    config.write_text(f"api_key: {value}\n", encoding="utf-8")
    result = run_check(config, tmp_path)
    assert result.returncode == 1
    assert "unable to read LiteLLM configuration" in result.stderr
    assert "never-print-this" not in result.stderr
    assert "Traceback" not in result.stderr


def test_unresolved_deployment_name_cannot_hide_an_alias_collision(gateway):
    add, data, run = gateway
    add("tenant-a", TERRA)
    data["model_list"].append(
        {
            "model_name": "os.environ/EXTRA_GROUP",
            "litellm_params": {"model": f"anthropic/{HAIKU}"},
        }
    )
    result = run()
    assert result.returncode == 1
    assert "resolve all model_list model_name values" in result.stderr


@pytest.mark.parametrize("group", [TERRA, ALIAS])
def test_rejects_deployments_conditioned_on_environment(gateway, group):
    add, data, run = gateway
    add("tenant-a", TERRA)
    for row in data["model_list"]:
        if row["model_name"] == group:
            row["model_info"] = {"supported_environments": ["development"]}
    result = run()
    assert result.returncode == 1
    assert "resolve supported_environments" in result.stderr
    assert (
        ALIAS in result.stderr
        and TERRA in result.stderr
        and "tenant-a" in result.stderr
    )


@pytest.mark.parametrize("same_reference", [True, False])
def test_named_credentials_cannot_hide_different_provider_settings(
    gateway, same_reference
):
    add, data, run = gateway
    add("tenant-a", TERRA)
    target, _, alias = data["model_list"]
    data["credential_list"] = [
        {
            "credential_name": name,
            "credential_info": {},
            "credential_values": {"api_base": f"https://{endpoint}.example.invalid"},
        }
        for name, endpoint in (
            ("Work Gateway", "target"),
            ("never-print-this", "other"),
        )
    ]
    target["litellm_params"]["litellm_credential_name"] = "Work Gateway"
    alias["litellm_params"] = dict(target["litellm_params"])
    if not same_reference:
        alias["litellm_params"]["litellm_credential_name"] = "never-print-this"
    result = run()
    if same_reference:
        assert result.returncode == 0, result.stderr
    else:
        assert result.returncode == 1
        assert "model/provider settings must match" in result.stderr
        assert "never-print-this" not in result.stderr


@pytest.mark.parametrize("target_proxy", [False, None])
@pytest.mark.parametrize("router_default", [False, True])
def test_named_credential_can_supply_an_explicitly_null_proxy_flag(
    gateway, target_proxy, router_default
):
    add, data, run = gateway
    add("tenant-a", TERRA)
    target, _, alias = data["model_list"]
    data["credential_list"] = [
        {
            "credential_name": "Work Gateway",
            "credential_info": {},
            "credential_values": {"use_litellm_proxy": True},
        }
    ]
    common = dict(target["litellm_params"])
    if router_default:
        data["router_settings"] = {
            "default_litellm_params": {"litellm_credential_name": "Work Gateway"}
        }
    else:
        common["litellm_credential_name"] = "Work Gateway"
    target["litellm_params"] = {**common, "use_litellm_proxy": target_proxy}
    alias["litellm_params"] = {**common, "use_litellm_proxy": None}
    result = run()
    if target_proxy is None:
        assert result.returncode == 0, result.stderr
    else:
        assert result.returncode == 1
        assert "model/provider settings must match" in result.stderr


def test_rejects_team_specific_override_of_a_checked_name(gateway):
    add, data, run = gateway
    add("tenant-a", TERRA)
    data["model_list"].append(
        {
            "model_name": "team-private-haiku",
            "litellm_params": {"model": f"anthropic/{HAIKU}"},
            "model_info": {"team_id": "team-a", "team_public_model_name": ALIAS},
        }
    )
    result = run()
    assert result.returncode == 1
    assert "LiteLLM redirects the alias or target" in result.stderr
    assert (
        ALIAS in result.stderr
        and TERRA in result.stderr
        and "tenant-a" in result.stderr
    )


def test_multiple_matching_deployments_and_unrelated_groups_pass(gateway):
    add, data, run = gateway
    add("tenant-a", TERRA)
    data["model_list"].extend(
        [
            {
                "model_name": ALIAS,
                "litellm_params": {"model": f"openai/{TERRA}", "api_key": "synthetic"},
            },
            {
                "model_name": "Internal Embeddings",
                "litellm_params": {"model": f"openai/{TERRA}"},
            },
        ]
    )
    result = run()
    assert result.returncode == 0, result.stderr


@pytest.mark.parametrize("profile", ["work", "personal", "compose"])
def test_shipped_configs(profile, tmp_path):
    if profile == "compose":
        config = ROOT / "deploy/compose/litellm/config.yaml"
        catalogs = ROOT / "deploy/compose/router/catalogs"
    else:
        config = ROOT / f"deploy/personal/litellm.{profile}.example.yaml"
        catalogs = tmp_path
        shutil.copyfile(
            ROOT / f"deploy/personal/{profile}.example.json",
            catalogs / f"{profile}.json",
        )
    result = run_check(config, catalogs)
    assert result.returncode == 0, result.stderr
