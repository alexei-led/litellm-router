import json

import pytest
from jsonschema import ValidationError
from test_fixtures_load import (
    FIXTURES,
    FORMAT,
    check_catalog,
    check_rating,
    normalized_rollout,
    validate,
)
from test_fixtures_load import (
    registry as registry,  # pytest discovers this imported fixture
)


@pytest.fixture
def catalog():
    return json.loads((FIXTURES / "catalog.json").read_text(encoding="utf-8"))


@pytest.mark.parametrize("pending", [False, True])
def test_stored_rating_rejects_invalid_activity(registry, pending):
    snapshot = json.loads((FIXTURES / "auto-snapshot.json").read_text())
    if pending:
        snapshot["pend"]["018bcfe5-6800-7000-8000-000000000001"]["r"] = snapshot[
            "rate"
        ].copy()
        rating = snapshot["pend"]["018bcfe5-6800-7000-8000-000000000001"]["r"]
    else:
        rating = snapshot["rate"]
    rating["act"] = "read"
    with pytest.raises(ValidationError):
        validate(registry, f"{FORMAT}#/$defs/auto-snapshot", snapshot)


def test_catalog_gateway_group_can_differ_from_model_id(registry, catalog):
    catalog["models"]["route-small"]["gateway_model"] = "shared-group"
    catalog["aliasDefaults"]["router/auto"] = "shared-group"
    check_catalog(registry, FIXTURES / "catalog.json", catalog)


@pytest.mark.parametrize(
    ("path", "value", "message"),
    [
        (("margin",), {"balanced": 1.1}, "catalog:"),
        (("activityHorizonRequests",), {"docs": 0}, "catalog:"),
        (("aliasDefaults", "wrong name"), "route-small", "catalog:"),
        (("aliasDefaults", "router/auto"), "unknown", r"aliasDefaults\.router/auto"),
        (("models", "route-small", "id"), "", "catalog:"),
        (("policy", "upgradePivotUsd"), 0, "catalog:"),
        (
            ("activities",),
            {"code": {"low": {"effort": "max"}}},
            r"activities\.code\.low\.effort",
        ),
        (("routes", "low", "model"), "unknown", r"routes\.low\.model"),
        (("routes", "low", "effort"), "max", r"routes\.low\.effort"),
        (
            ("activities",),
            {"code": {"low": {"model": "unknown", "effort": "low"}}},
            r"activities\.code\.low\.model",
        ),
        (("candidateOrder",), ["route-small"], "candidateOrder"),
        (("candidateOrder", 0), "unknown", "candidateOrder"),
        (("candidateOrder", 0), "route-big", "catalog:"),
        (("routingEngine",), "auto", r"rollout\.engine"),
    ],
)
def test_invalid_catalog_policy(registry, catalog, path, value, message):
    target = catalog
    for part in path[:-1]:
        target = target[part]
    target[path[-1]] = value
    with pytest.raises(ValueError, match=message):
        check_catalog(registry, FIXTURES / "catalog.json", catalog)


@pytest.mark.parametrize("cell", [{"model": "route-small"}, {"effort": "low"}])
def test_sparse_activity_override_and_distinct_native_id(registry, catalog, cell):
    catalog["models"]["route-small"]["id"] = "native-id"
    catalog["activities"] = {"code": {"low": cell}}
    check_catalog(registry, FIXTURES / "catalog.json", catalog)


@pytest.mark.parametrize(
    ("legacy", "explicit", "expected"),
    [
        (None, None, ("live", "table")),
        ("table", None, ("live", "table")),
        ("shadow", None, ("shadow", "table")),
        ("auto", None, ("live", "auto")),
        ("shadow", {"state": "live", "engine": "table"}, ("live", "table")),
        (None, {"state": "off", "engine": "auto"}, ("off", "auto")),
    ],
)
def test_rollout_normalization(registry, catalog, legacy, explicit, expected):
    catalog.pop("rollout")
    catalog.pop("routingEngine")
    if legacy is not None:
        catalog["routingEngine"] = legacy
    if explicit is not None:
        catalog["rollout"] = explicit
    check_catalog(registry, FIXTURES / "catalog.json", catalog)
    assert normalized_rollout(catalog) == dict(
        zip(("state", "engine"), expected, strict=False)
    )


@pytest.mark.parametrize(
    ("key", "value", "error"),
    [
        ("act", "uncertain", None),
        ("act", "read", ValidationError),
        ("conf", 1.1, ValidationError),
        ("continuation", None, None),
        ("phase", {"choice": "verify", "p": 1}, None),
        ("phase", {"choice": "review", "p": 1}, ValidationError),
        (
            "p",
            {"micro": 0, "low": 0, "medium": 0, "high": 0, "uncertain": 0},
            ValueError,
        ),
    ],
)
def test_classifier_rating(registry, key, value, error):
    rating = {
        "tier": "uncertain",
        "act": "code",
        "conf": 0.5,
        "p": {"micro": 0, "low": 0, "medium": 0, "high": 0, "uncertain": 1},
    }
    rating[key] = value

    def check():
        validate(registry, f"{FORMAT}#/$defs/rating", rating)
        check_rating(rating)

    if error is None:
        check()
    else:
        with pytest.raises(error):
            check()


@pytest.mark.parametrize("mixed", [False, True])
def test_own_history_catalog_requires_one_provider(registry, catalog, mixed):
    for model in catalog["models"].values():
        model["provider"] = "mock-a"
    catalog["models"]["route-small"]["requiresOwnHistory"] = True
    if mixed:
        catalog["models"]["route-big"]["provider"] = "mock-other"
        with pytest.raises(ValueError, match="requiresOwnHistory"):
            check_catalog(registry, FIXTURES / "catalog.json", catalog)
    else:
        check_catalog(registry, FIXTURES / "catalog.json", catalog)
