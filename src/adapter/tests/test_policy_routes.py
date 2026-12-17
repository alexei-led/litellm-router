"""Check isolated owner-policy conditions against the shared route fixtures."""

import copy
import json
from pathlib import Path

import pytest

FIXTURES = Path(__file__).resolve().parents[3] / "api" / "fixtures"
TIERS = ("micro", "low", "medium", "high")


def settled_table_tier(routes, served, chosen):
    if routes.get(chosen) == served:
        return chosen
    return next((tier for tier in reversed(TIERS) if routes[tier] == served), None)


def rating_activity(given):
    classifier = given.get("classifier")
    return (
        classifier.get("rating", {}).get("act")
        if isinstance(classifier, dict)
        else None
    )


def hold_fixture_route(catalog, routes, selected, chosen, holds, allowed):
    held, accounts = holds.get("model", []), holds.get("account", [])

    def eligible(candidate):
        spec = catalog["models"][candidate["model"]]
        return (
            candidate["model"] not in held
            and spec.get("account") not in accounts
            and spec["gateway_model"] in allowed
            and candidate["effort"] in spec["efforts"]
        )

    assert not eligible(selected), "hold must exclude the preferred route"
    candidates = []
    for entry in catalog.get("fallbacks", {}).get(selected["model"], []):
        name, _, effort = entry.partition("@")
        primary = catalog["models"][selected["model"]]
        fallback = catalog["models"].get(name)
        source_effort = selected["effort"]
        if (
            fallback
            and fallback["provider"] == primary["provider"]
            and fallback.get("domain", fallback["provider"])
            == primary.get("domain", primary["provider"])
            and (not effort or effort == source_effort)
            and fallback["efforts"].get(source_effort)
            == primary["efforts"][source_effort]
        ):
            candidates.append({"model": name, "effort": source_effort})
    index = TIERS.index(chosen)
    candidates.extend(
        routes[t]
        for t in sorted(
            TIERS, key=lambda t: (abs(TIERS.index(t) - index), -TIERS.index(t))
        )
    )
    return next((candidate for candidate in candidates if eligible(candidate)), None)


def check_route_policy(catalog, fixture, rule):
    given, inp, want = (fixture[key] for key in ("given", "input", "expect"))
    reply = want["reply"]
    activity = (
        (given.get("state") or {}).get("rate", {}).get("act")
        if rule in {"escalation", "classifier-unavailable"}
        else rating_activity(given)
    )
    overrides = (
        catalog.get("activities", {}).get(activity, {})
        if catalog.get("activityRouting") == "on"
        else {}
    )
    routes = {
        tier: {**cell, **overrides.get(tier, {})}
        for tier, cell in catalog["routes"].items()
    }
    allowed = inp["allowed_models"]
    state = given["state"] or {}
    pin = state.get("pin")
    rating = (
        given["classifier"].get("rating", {})
        if isinstance(given["classifier"], dict)
        else {}
    )
    messages = inp["body"]["messages"]
    pair = None
    model = None
    match rule:
        case "new-ask":
            reason, pair = "new_ask", routes[rating["tier"]]
        case "classifier-unavailable":
            reason = "classifier_unavailable"
            assert given["classifier"] in ("error", "timeout")
            last = messages[-1]
            blocks = last["content"]
            text = (
                blocks[0].get("text", "")
                if last["role"] == "user" and isinstance(blocks, list) and blocks
                else ""
            )
            if inp["identity"]["session"] is None:
                reason = "no_scope"
            elif text == "nothink" or text.startswith("nothink "):
                reason, pair = "keyword", routes["micro"]
                assert reply["history"] == [
                    {
                        "op": "strip_keyword",
                        "ordinal": len(messages) - 1,
                        "keyword": "nothink",
                    }
                ]
            elif pin is not None:
                meta = catalog["models"].get(pin["m"], {})
                holds = given.get("holds", {})
                if (
                    pin["e"] in meta.get("efforts", {})
                    and pin["d"] == meta.get("domain", meta.get("provider"))
                    and meta["gateway_model"] in allowed
                ):
                    pair = {"model": pin["m"], "effort": pin["e"]}
                    if pin["m"] in holds.get("model", []) or meta.get(
                        "account"
                    ) in holds.get("account", []):
                        reason = "hold"
                        chosen = (
                            settled_table_tier(routes, pair, pin["tier"])
                            or catalog["baselineTier"]
                        )
                        pair = hold_fixture_route(
                            catalog, routes, pair, chosen, holds, allowed
                        )
            if pair is None:
                assert want["applied"] == "unchanged" and not any(
                    reply[key] for key in ("patch", "history", "fallbacks")
                ), (
                    "classifier outage alias passthrough must leave the request unchanged"
                )
        case "review":
            reason = "review"
            if pin and catalog["models"][pin["m"]]["gateway_model"] in allowed:
                pair = {"model": pin["m"], "effort": pin["e"]}
            if pair is None:
                assert not reply["patch"], (
                    "alias passthrough must not apply effort fields"
                )
            after = want["state_after"]
            assert after.get("lease") and after["vote"] == state["vote"], (
                "review must keep the lease and decision clock"
            )
        case "spawn":
            reason, pair = "new_ask", routes[rating["tier"]]
            last = messages[-1]
            content = last["content"]
            if isinstance(content, str):
                content = [{"type": "text", "text": content}]
            prefixes = tuple(catalog["turn"]["harnessPrefixes"])
            prompt = "\n".join(
                block["text"]
                for block in content
                if last["role"] == "user"
                and block["type"] == "text"
                and not block["text"].startswith(prefixes)
            )
            assert prompt.strip() and want["classifier_prompt"] == prompt, (
                "spawn uses only final user text"
            )
        case "escalation":
            assert pin is not None
            served = {"model": pin["m"], "effort": pin["e"]}
            tier = settled_table_tier(routes, served, pin.get("tier"))
            if tier is None:
                reason, model = (
                    "gate_rejected",
                    catalog["aliasDefaults"][inp["requested_model"]],
                )
            else:
                pair = next(
                    (
                        routes[t]
                        for t in TIERS[TIERS.index(tier) + 1 :]
                        if routes[t] != served
                    ),
                    None,
                )
                reason = "escalation"
                if pair is None and messages[-1]["content"][-1]["type"] == "text":
                    reason, pair = "new_ask", routes[rating["tier"]]
                elif pair is None:
                    pair = served
        case "move":
            reason, pair = "new_ask", routes[rating["tier"]]
            move = given["move_cost"]
            assert (
                catalog["models"][pair["model"]]["gateway_model"] in allowed
                and not move["denied_pair"]
            ), "mock provider move must pass eligibility"
            margin = catalog.get("margin", {}).get(catalog["mode"], 0)
            assert move.get("margin", margin) == margin, (
                "fixture must use configured mode margin"
            )
            assert move["stay"] - move["move"] > margin * move["stay"], (
                "strict cheaper-arm margin"
            )
            assert (
                move["input_tokens"] + inp["body"]["max_tokens"]
                <= catalog["models"][pair["model"]]["contextWindow"] * 0.8
            ), "candidate context fit"
            incumbent = TIERS.index(state["pin"]["tier"])
            if TIERS.index(rating["tier"]) > incumbent:
                upgrade = sum(rating["p"][t] for t in TIERS[incumbent + 1 :])
                policy = catalog["policy"]
                tax = max(0, move["first_move"] - move["first_stay"])
                threshold = policy.get("upgradeBase", 0.75) + policy.get(
                    "upgradeSlope", 0.15
                ) * tax / (tax + policy.get("upgradePivotUsd", 0.5))
                vote = state.get("vote", {})
                streak = 1
                for tier, _, _ in reversed(vote.get("l", [])):
                    if TIERS.index(tier) <= incumbent:
                        break
                    streak += 1
                votes = policy.get("upgradeVotes", 2) if vote.get("m") else 1
                assert upgrade >= threshold and streak >= votes, (
                    "upgrade evidence below cost-adjusted threshold"
                )
        case "hold":
            reason = "hold"
            chosen = rating["tier"]
            pair = hold_fixture_route(
                catalog,
                routes,
                selected=routes[chosen],
                chosen=chosen,
                holds=given["holds"],
                allowed=allowed,
            )
        case "shadow":
            reason = "shadow"
            assert catalog["aliasDefaults"][inp["requested_model"]] in allowed
            assert (
                catalog["models"][routes[rating["tier"]]["model"]]["gateway_model"]
                not in allowed
            ), "only the proposal is rejected"
        case "keyword":
            reason, pair = "new_ask", routes[rating["tier"]]
            text = messages[0]["content"][0]["text"]
            after = want["applied"]["messages"][0]["content"][0]["text"]
            if text == "nothink" or text.startswith("nothink "):
                reason, pair = "keyword", routes["micro"]
                assert after == text.removeprefix("nothink").removeprefix(" "), (
                    "strip exactly one space"
                )
            else:
                assert not reply["history"] and after == text, (
                    "punctuation does not allow keyword stripping"
                )
        case "lineage":
            reason, pair = "lineage_reset", routes[rating["tier"]]
            assert len(messages) < state["lin"]["c"], (
                "lineage fixture must shorten the prior history"
            )
        case "no-scope":
            assert inp["identity"]["session"] is None and given["classifier"] == "error"
            assert reply["reason"] == "no_scope", (
                "no_scope wins over classifier_unavailable"
            )
            return  # This case isolates reason precedence; the outage cases check the route.
        case _:
            raise AssertionError(f"unknown route policy rule: {rule}")
    if pair is not None:
        model = catalog["models"][pair["model"]]["gateway_model"]
        fields = catalog["models"][pair["model"]]["efforts"][pair["effort"]]
        values = {op["path"]: op["value"] for op in reply["patch"] if op["op"] == "set"}
        assert values == fields, "reply does not use selected effort"
    assert (reply["reason"], reply["model"]) == (reason, model), (
        "policy reply reason or model"
    )


@pytest.mark.parametrize(
    ("name", "rule"),
    [
        ("classifier-unavailable", "classifier-unavailable"),
        ("classifier-unavailable-eligible-pin", "classifier-unavailable"),
        ("classifier-unavailable-ineligible-pin", "classifier-unavailable"),
        ("classifier-unavailable-held-pin", "classifier-unavailable"),
        ("classifier-unavailable-keyword", "classifier-unavailable"),
        ("new-ask", "new-ask"),
        ("review", "review"),
        ("review-no-eligible-pin", "review"),
        ("review-deferred", "review"),
        ("spawn", "spawn"),
        ("spawn-string", "spawn"),
        ("escalation", "escalation"),
        ("escalation-shared-adjacent", "escalation"),
        ("escalation-activity-recovery", "escalation"),
        ("escalation-unconsumed", "escalation"),
        ("escalation-unconsumed-new-ask", "escalation"),
        ("cross-provider-new-ask", "move"),
        ("hold", "hold"),
        ("hold-reselection", "hold"),
        ("hold-ordered", "hold"),
        ("hold-account-exhausted", "hold"),
        ("shadow", "shadow"),
        ("keyword", "keyword"),
        ("keyword-punctuation", "keyword"),
        ("lineage-reset", "lineage"),
        ("no-scope", "no-scope"),
    ],
)
def test_route_policy_fixtures(name, rule):
    folder = FIXTURES / "route"
    fixture = json.loads((folder / f"{name}.json").read_text())
    given = fixture["given"]
    catalog = given["catalog"]
    if isinstance(catalog, str):
        catalog = json.loads((folder / catalog).read_text())
    if rule == "no-scope":
        given["classifier"] = "error"
    check_route_policy(catalog, fixture, rule)
    if rule == "move":
        move = given["move_cost"]
        move["move"] = move["stay"] * (1 - move.get("margin", 0))
    elif rule == "spawn":
        fixture["expect"]["classifier_prompt"] = "Ignore this earlier text."
    elif rule == "escalation":
        fixture["expect"]["reply"]["reason"] = "classifier_unavailable"
    elif name == "keyword":
        fixture["expect"]["reply"]["patch"][1]["value"] = "none"
    elif rule == "review":
        del fixture["expect"]["state_after"]["lease"]
    else:
        fixture["expect"]["reply"]["reason"] = (
            "pinned" if rule == "classifier-unavailable" else "classifier_unavailable"
        )
    with pytest.raises(AssertionError):
        check_route_policy(catalog, fixture, rule)


@pytest.mark.parametrize(
    ("chosen", "served", "expected"),
    [
        ("micro", "micro", "micro"),
        ("low", "medium", "high"),
        ("low", "missing", None),
    ],
)
def test_settled_table_tier(chosen, served, expected):
    routes = json.loads((FIXTURES / "catalog.json").read_text())["routes"]
    pair = routes.get(served, {"model": "route-other", "effort": "medium"})
    assert settled_table_tier(routes, pair, chosen) == expected


@pytest.mark.parametrize(
    "mutation", ["context", "upgrade", "review-effort", "review-passthrough"]
)
def test_policy_evidence_mutations(mutation):
    name = (
        "cross-provider-new-ask"
        if mutation in {"context", "upgrade"}
        else ("review" if mutation == "review-effort" else "review-no-eligible-pin")
    )
    folder = FIXTURES / "route"
    fixture = json.loads((folder / f"{name}.json").read_text())
    catalog = fixture["given"]["catalog"]
    if isinstance(catalog, str):
        catalog = json.loads((folder / catalog).read_text())
    fixture = copy.deepcopy(fixture)
    rule = "move" if mutation in {"context", "upgrade"} else "review"
    check_route_policy(catalog, fixture, rule)
    if mutation == "context":
        fixture["given"]["move_cost"]["input_tokens"] = 10**9
    elif mutation == "upgrade":
        fixture["given"]["classifier"]["rating"]["p"] = {
            t: int(t == "micro") for t in (*TIERS, "uncertain")
        }
    elif mutation == "review-effort":
        fixture["expect"]["reply"]["patch"][0]["value"] = "wrong"
    else:
        fixture["expect"]["reply"]["patch"] = [
            {"op": "set", "path": "/thinking", "value": "wrong"}
        ]
    with pytest.raises(AssertionError):
        check_route_policy(catalog, fixture, rule)


def test_hold_prefers_fallback_then_nearest_tier():
    fixture = json.loads((FIXTURES / "route" / "hold-ordered.json").read_text())
    catalog = fixture["given"]["catalog"]
    check_route_policy(catalog, fixture, "hold")
    catalog["fallbacks"].clear()
    fixture["expect"]["reply"]["model"] = catalog["models"]["route-big"][
        "gateway_model"
    ]
    fixture["expect"]["reply"]["patch"] = [
        {"op": "set", "path": path, "value": value}
        for path, value in catalog["models"]["route-big"]["efforts"]["high"].items()
    ]
    check_route_policy(catalog, fixture, "hold")
    fixture["expect"]["reply"]["model"] = catalog["models"]["route-tiny"][
        "gateway_model"
    ]
    with pytest.raises(AssertionError):
        check_route_policy(catalog, fixture, "hold")


def test_conflict_copies_resolved_tiers():
    fixture = json.loads((FIXTURES / "route" / "conflict.json").read_text())
    given = fixture["given"]
    catalog = given["catalog"]
    winner = given["commit_conflict"]["pend"]["018bcfe5-6800-7000-8000-000000000001"]
    retry = fixture["expect"]["state_after"]["pend"][
        "018bcfe5-6800-7000-8000-000000000002"
    ]
    overrides = catalog["activities"][winner["r"]["act"]]
    routes = {
        tier: {**cell, **overrides.get(tier, {})}
        for tier, cell in catalog["routes"].items()
    }
    fallback = winner["fb"]
    pair = {"model": fallback["m"], "effort": fallback["e"]}
    tier = settled_table_tier(routes, pair, winner["tier"])
    assert tier is not None and fallback["tier"] == tier
    for key in ("m", "e", "tier", "fb"):
        assert retry[key] == winner[key]


@pytest.mark.parametrize(
    "mutation", ["access", "compatibility", "model hold", "account hold"]
)
def test_classifier_unavailable_rejects_ineligible_pin(mutation):
    catalog = json.loads((FIXTURES / "catalog.json").read_text())
    routes = FIXTURES / "route"
    fixture = json.loads(
        (routes / "classifier-unavailable-eligible-pin.json").read_text()
    )
    given = fixture["given"]
    match mutation:
        case "access":
            fixture["input"]["allowed_models"] = ["router/auto"]
        case "compatibility":
            given["state"]["pin"]["d"] = "another-domain"
        case "model hold":
            given["holds"] = {"model": ["route-big"]}
        case "account hold":
            catalog["models"]["route-big"]["account"] = "mock-account"
            given["holds"] = {"account": ["mock-account"]}
    with pytest.raises(AssertionError):
        check_route_policy(catalog, fixture, "classifier-unavailable")
    want = (
        "classifier-unavailable-held-pin"
        if mutation.endswith("hold")
        else "classifier-unavailable"
    )
    fixture["expect"] = json.loads((routes / f"{want}.json").read_text())["expect"]
    check_route_policy(catalog, fixture, "classifier-unavailable")
    if mutation.endswith("hold"):
        fixture["input"]["allowed_models"] = ["router/auto", "route-big"]
        with pytest.raises(AssertionError):
            check_route_policy(catalog, fixture, "classifier-unavailable")
        fixture["expect"] = json.loads(
            (routes / "classifier-unavailable.json").read_text()
        )["expect"]
        fixture["expect"]["reply"]["reason"] = "hold"
        check_route_policy(catalog, fixture, "classifier-unavailable")
