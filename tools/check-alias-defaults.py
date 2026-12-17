#!/usr/bin/env python3
"""Check G0.8 against a LiteLLM config and the sidecar's tenant catalog directory."""

import argparse
import json
import re
import sys
from pathlib import Path
from typing import TypeGuard
from urllib.parse import unquote

import yaml

# These fields do not change the model or provider of an individual deployment.
NON_ROUTING_PARAMS = frozenset(
    {
        "api_key",
        "tpm",
        "rpm",
        "itpm",
        "otpm",
        "tpd",
        "rpd",
        "daily_reset_time",
        "order",
        "weight",
        "tiered_pricing",
        "cost_per_second",
    }
)
PRICING_PREFIXES = (
    "input_cost_per_",
    "output_cost_per_",
    "cache_creation_input_token_cost",
    "cache_creation_input_audio_token_cost",
    "cache_read_input_token_cost",
    "cache_read_input_audio_token_cost",
    "explicit_cache_read_input_token_cost",
)
# Both pinned LiteLLM cores admit every chat-shaped call if a deployment allows any of these paths.
CHAT_ENDPOINTS = frozenset(
    {
        "/chat/completions",
        "/completions",
        "/messages",
        "/responses",
        "/generatecontent",
        "/streamgeneratecontent",
        "/interactions",
        "/responses/compact",
    }
)


def identifier(value: object) -> TypeGuard[str]:
    return (
        isinstance(value, str) and bool(value) and not any(c.isspace() for c in value)
    )


def unique_object(pairs: list[tuple[str, object]]) -> dict[str, object]:
    result: dict[str, object] = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON key")
        result[key] = value
    return result


def catalog_defaults(catalog_dir: Path):
    seen = set()
    for path in sorted(catalog_dir.iterdir()):
        if not path.name.endswith(".json") or path.is_dir():
            continue
        encoded = path.name.removesuffix(".json")
        tenant = unquote(encoded)
        if re.search(r"%(?![0-9a-fA-F]{2})", encoded) or not re.fullmatch(
            r"[A-Za-z0-9._@/+\-]{1,128}", tenant
        ):
            raise ValueError("invalid catalog tenant filename")
        if tenant in seen:
            raise ValueError(f"duplicate catalog for tenant {tenant!r}")
        seen.add(tenant)
        if not path.is_file():
            raise ValueError(f"tenant {tenant!r}: catalog is not a regular file")
        try:
            data = json.loads(
                path.read_text(encoding="utf-8"), object_pairs_hook=unique_object
            )
        except (ValueError, UnicodeError) as exc:
            raise ValueError(f"invalid JSON catalog for tenant {tenant!r}") from exc
        if (
            not isinstance(data, dict)
            or not isinstance(defaults := data.get("aliasDefaults"), dict)
            or not defaults
        ):
            raise ValueError(
                f"tenant {tenant!r}: expected a nonempty aliasDefaults map"
            )
        models = data.get("models")
        if not isinstance(models, dict):
            raise ValueError(f"tenant {tenant!r}: expected a models map")
        targets = {
            model["gateway_model"]
            for model in models.values()
            if isinstance(model, dict) and identifier(model.get("gateway_model"))
        }
        for alias, target in defaults.items():
            if (
                not identifier(alias)
                or not identifier(target)
                or target not in targets
                or alias in targets
            ):
                raise ValueError(
                    f"tenant {tenant!r}: invalid aliasDefaults entry for {alias!r}; expected a distinct alias and a declared gateway_model"
                )
            yield tenant, alias, target
    if not seen:
        raise ValueError("no tenant catalogs found in --catalog-dir")


def deployments(model_list: object) -> dict[str, list[dict]]:
    if not isinstance(model_list, list):
        raise ValueError("expected a LiteLLM config with a model_list")
    groups: dict[str, list[dict]] = {}
    for row in model_list:
        if (
            not isinstance(row, dict)
            or not isinstance(name := row.get("model_name"), str)
            or not name
        ):
            raise ValueError("model_list entry has no valid model_name")
        # An unresolved name on even an unrelated entry can add a deployment to a checked group.
        if name.startswith("os.environ/"):
            raise ValueError("resolve all model_list model_name values before checking")
        groups.setdefault(name, []).append(row)
    return groups


def endpoint_path(endpoint: str) -> str:
    path = "/" + endpoint.strip().strip("/").casefold()
    path = path.removeprefix("/openai").removeprefix("/v1beta").removeprefix("/v1")
    return "/" + path.rsplit(":", 1)[-1] if ":" in path else path


def messages_eligible(info: dict, where: str) -> bool:
    endpoints = info.get("supported_endpoints")
    if isinstance(endpoints, str) and endpoints.startswith("os.environ/"):
        raise ValueError(f"{where}: resolve supported_endpoints before checking")
    enforce = info.get("enforce_supported_endpoints")
    if enforce is None or enforce is False:
        return True
    if enforce is not True:
        raise ValueError(f"{where}: enforce_supported_endpoints must be a boolean")
    if endpoints is None:
        return True  # LiteLLM does not enforce an absent declaration.
    if isinstance(endpoints, str):
        endpoints = [endpoints]
    if not isinstance(endpoints, list) or not all(
        isinstance(value, str)
        and value.isascii()
        and not value.startswith("os.environ/")
        for value in endpoints
    ):
        raise ValueError(
            f"{where}: supported_endpoints must declare resolved ASCII paths"
        )
    return any(endpoint_path(value) in CHAT_ENDPOINTS for value in endpoints)


def upstream(
    deployment: dict, where: str, *, default_credential: bool
) -> tuple[str, str, str | None] | None:
    info = deployment.get("model_info")
    if info is not None and not isinstance(info, dict):
        raise ValueError(f"{where}: invalid model_info")
    info = info or {}
    if info.get("supported_environments") is not None:
        raise ValueError(
            f"{where}: resolve supported_environments before checking the active deployments"
        )
    if info.get("team_id") is not None:
        raise ValueError(f"{where}: the checked group must not be team-specific")
    params = deployment.get("litellm_params")
    if not isinstance(params, dict) or not identifier(model := params.get("model")):
        raise ValueError(f"{where}: invalid litellm_params.model")
    # Strategies can run before LiteLLM filters by endpoint.
    if model.startswith(("os.environ/", "auto_router/")) or "*" in model:
        raise ValueError(
            f"{where}: use a concrete provider model, not a strategy, pattern or environment reference"
        )
    blocked = info.get("blocked")
    if blocked is not None and not isinstance(blocked, bool):
        raise ValueError(f"{where}: model_info.blocked must be a resolved boolean")
    if blocked or not messages_eligible(info, where):
        return None
    mode = info.get("mode")
    if mode is not None and (
        not isinstance(mode, str) or mode.startswith("os.environ/")
    ):
        raise ValueError(f"{where}: model_info.mode must be resolved")
    if mode == "batch":
        raise ValueError(
            f"{where}: keep batch deployments out of checked Messages groups"
        )
    endpoints = info.get("supported_endpoints")
    # Native protocol opt-in uses exact list membership, not eligibility normalization.
    native = tuple(
        path
        for path in ("/v1/messages", "/v1/responses")
        if isinstance(endpoints, list) and path in endpoints
    )
    provider, credential, proxy = (
        params.get(key)
        for key in (
            "custom_llm_provider",
            "litellm_credential_name",
            "use_litellm_proxy",
        )
    )
    if (
        (provider is not None and not identifier(provider))
        or (
            credential is not None
            and (not isinstance(credential, str) or not credential)
        )
        or (proxy is not None and not isinstance(proxy, bool))
    ):
        raise ValueError(f"{where}: invalid provider settings in litellm_params")
    # Keep provider-specific overrides and named credential references; do not
    # resolve or print any deployment values other than the model/provider labels.
    if not all(isinstance(key, str) for key in params):
        raise ValueError(f"{where}: litellm_params keys must be strings")
    compared = {
        key: value
        for key, value in params.items()
        if value is not None
        and key not in NON_ROUTING_PARAMS
        and not key.startswith(PRICING_PREFIXES)
    }
    if (
        proxy is None
        and "use_litellm_proxy" in params
        and (credential is not None or default_credential)
    ):
        # Registration drops a null, so a local or router-default credential can fill the flag.
        compared["use_litellm_proxy"] = None
    compared.setdefault("use_litellm_proxy", False)
    dispatch = (
        mode,
        native,
        info.get("base_model"),
        info.get("deferred_tools"),
        info.get("default_reasoning_effort"),
    )
    try:
        fingerprint = json.dumps((compared, dispatch), sort_keys=True, allow_nan=False)
    except (TypeError, ValueError, RecursionError) as exc:
        raise ValueError(
            f"{where}: deployment settings must contain static JSON-compatible values"
        ) from exc
    return fingerprint, model, provider


def check(config: object, catalog_dir: Path) -> int:
    if not isinstance(config, dict):
        raise ValueError("expected a LiteLLM config with a model_list")
    groups = deployments(config.get("model_list"))
    if config.get("include"):
        raise ValueError("resolve LiteLLM config includes before checking model_list")
    settings = config.get("general_settings") or {}
    if not isinstance(settings, dict) or settings.get("store_model_in_db") not in (
        None,
        False,
    ):
        raise ValueError(
            "G0.8 requires a static model_list, not database-backed models"
        )
    router = config.get("router_settings") or {}
    litellm = config.get("litellm_settings") or {}
    if not isinstance(router, dict) or not isinstance(litellm, dict):
        raise ValueError("invalid LiteLLM settings")
    defaults = router.get("default_litellm_params")
    if defaults is not None and not isinstance(defaults, dict):
        raise ValueError("expected resolved router_settings.default_litellm_params")
    default_credential = (
        defaults is not None and defaults.get("litellm_credential_name") is not None
    )
    redirects = set()
    for mapping in (router.get("model_group_alias"), litellm.get("model_alias_map")):
        if mapping is not None:
            if not isinstance(mapping, dict):
                raise ValueError("invalid LiteLLM model alias map")
            redirects.update(mapping)
    # A team-public name can replace an exact global group for a team request.
    for rows in groups.values():
        for row in rows:
            info = row.get("model_info")
            name = (
                info.get("team_public_model_name") if isinstance(info, dict) else None
            )
            if isinstance(name, str):
                if name.startswith("os.environ/"):
                    raise ValueError(
                        "resolve team_public_model_name values before checking"
                    )
                redirects.add(name)
    shared: dict[str, tuple[str, str]] = {}
    count = 0
    for tenant, alias, target in catalog_defaults(catalog_dir):
        where = f"alias {alias!r}, tenant {tenant!r}: expected target {target!r}"
        if alias in redirects or target in redirects:
            raise ValueError(f"{where}, but LiteLLM redirects the alias or target")
        other_tenant, other_target = shared.setdefault(alias, (tenant, target))
        if other_target != target:
            raise ValueError(
                f"{where}, but shared alias targets {other_target!r} for tenant {other_tenant!r}; use distinct routed aliases"
            )
        if not groups.get(target):
            raise ValueError(f"{where}, which is missing from model_list")
        if not groups.get(alias):
            raise ValueError(f"{where}, but alias is missing from model_list")
        expected = {
            spec[0]
            for row in groups[target]
            if (
                spec := upstream(
                    row,
                    f"{where} (target deployment)",
                    default_credential=default_credential,
                )
            )
            is not None
        }
        if not expected:
            raise ValueError(f"{where}, which has no deployment eligible for Messages")
        actual = [
            spec
            for row in groups[alias]
            if (
                spec := upstream(
                    row,
                    f"{where} (alias deployment)",
                    default_credential=default_credential,
                )
            )
            is not None
        ]
        if not actual:
            raise ValueError(
                f"{where}, but the alias has no deployment eligible for Messages"
            )
        for fingerprint, model, provider in actual:
            if fingerprint not in expected:
                raise ValueError(
                    f"{where}, got alias deployment model {model!r} (provider override {provider!r}); model/provider settings must match a target deployment"
                )
        count += 1
    return count


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--litellm-config", type=Path, required=True, help="assembled LiteLLM YAML"
    )
    parser.add_argument(
        "--catalog-dir",
        type=Path,
        required=True,
        help="sidecar directory of <tenant>.json catalogs",
    )
    args = parser.parse_args()
    try:
        config = yaml.safe_load(args.litellm_config.read_text(encoding="utf-8"))
    except Exception as exc:
        # PyYAML parser and constructor exceptions can quote configuration values.
        print(
            f"G0.8: unable to read LiteLLM configuration ({type(exc).__name__})",
            file=sys.stderr,
        )
        return 1
    try:
        count = check(config, args.catalog_dir)
    except (OSError, UnicodeError) as exc:
        print(
            f"G0.8: unable to read tenant catalogs ({type(exc).__name__})",
            file=sys.stderr,
        )
        return 1
    except ValueError as exc:
        print(f"G0.8: {exc}", file=sys.stderr)
        return 1
    print(
        f"G0.8: {count} tenant/alias pairs match their configured default deployments"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
