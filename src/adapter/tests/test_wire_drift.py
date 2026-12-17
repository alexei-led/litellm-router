"""Check the adapter's wire subset against shared OpenAPI and reply vectors."""

import asyncio
import json
from types import SimpleNamespace

import pytest
from adapter_test_support import modules as modules
from test_fixtures_load import FIXTURES, WIRE, example, reply_vectors
from test_fixtures_load import registry as registry


def test_adapter_constants_match_openapi(modules, registry):
    adapter, _ = modules
    components = registry.contents(WIRE)["components"]
    assert (
        adapter.WIRE_VERSION
        == components["parameters"]["x-router-contract"]["schema"]["const"]
    )
    schemas = components["schemas"]
    variants = {
        variant["properties"]["op"]["const"]: variant
        for variant in schemas["Patch"]["oneOf"]
    }
    assert variants.keys() == {"set", "remove"}
    for op, variant in variants.items():
        assert adapter.PATCH_PATHS == set(variant["properties"]["path"]["enum"]), op
    system = schemas["Projection"]["properties"]["system"]["items"]["properties"]
    tool_result = next(
        variant["properties"]
        for variant in schemas["Block"]["oneOf"]
        if variant["properties"]["type"].get("const") == "tool_result"
    )
    assert adapter.SYSTEM_CLIP == system["text"]["maxLength"]
    assert adapter.TOOL_RESULT_CLIP == tool_result["text"]["maxLength"]


def guard_reply(adapter, monkeypatch, raw):
    cb = adapter.RouterAdapter()

    async def allowed(*_args):
        return None, False

    # A gateway accepts both configured names in one signature domain. The
    # real adapter still checks the reply shape, patch, history, and fallback.
    monkeypatch.setattr(cb, "_target_check", allowed)
    monkeypatch.setattr(cb, "_group_identity", lambda *_args: ("provider", "domain"))
    monkeypatch.setattr(cb, "_effort_beta_models", lambda _data, _token, groups: groups)
    data = {
        "model": "router/auto",
        "messages": [
            {"role": "assistant", "content": "ok"},
            {"role": "user", "content": "Next question"},
        ],
    }
    check, _ = asyncio.run(
        cb._guard(
            data,
            adapter.validate_route_reply(raw),
            SimpleNamespace(team_id="test"),
            None,
            ("route-small", "route-big"),
        )
    )
    return check


REPLIES = json.loads((FIXTURES / "vectors" / "route-reply.json").read_bytes())


def test_valid_reply_vector_passes_adapter_guard(modules, monkeypatch):
    adapter, _ = modules
    assert guard_reply(adapter, monkeypatch, example(REPLIES["base"])) is None


@pytest.mark.parametrize(
    ("raw", "check"),
    [pytest.param(raw, check, id=name) for name, raw, check in reply_vectors(REPLIES)],
)
def test_invalid_reply_vector_is_rejected(modules, monkeypatch, raw, check):
    adapter, _ = modules
    if check is None:
        with pytest.raises(adapter.ServiceFault):
            adapter.validate_route_reply(raw)
    else:
        assert guard_reply(adapter, monkeypatch, raw) == check


@pytest.mark.parametrize(
    ("status", "error_class"),
    [
        (400, "invalid_request"),
        (401, "authentication"),
        (403, "permission_denied"),
        (404, "not_found"),
        (408, None),
        (429, "rate_limit"),
        (500, "server"),
        (501, "server"),
        (504, "server"),
        (529, "server"),
        (599, "server"),
        (418, None),
    ],
)
def test_mapped_error_classes_follow_contract(modules, status, error_class):
    # OpenAPI intentionally allows an arbitrary string. Contract §5.2 defines these mappings.
    adapter, _ = modules

    class MappedError(Exception):
        status_code: int

    error = MappedError()
    error.status_code = status
    assert adapter.classify_exception(error) == (status, error_class)
