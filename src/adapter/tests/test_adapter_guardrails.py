"""Exercise the adapter with the pinned proxy and synthetic HTTP boundaries."""

import asyncio
from copy import deepcopy

import pytest
from adapter_test_support import (
    ALIAS,
    assert_rejected,
    close_proxy_callback,
    keyword_case,
    load,
    snapshot_hook_body,
)
from test_fixtures_load import example


@pytest.mark.parametrize(
    ("restriction", "reject"),
    [
        ("allow", None),
        ("absent", None),
        ("lookup-error", 2),
        ("user", 2),
        ("key", 2),
        ("config-key", 2),
        ("key-alias", 2),
        ("agent", 2),
        ("key-budget", 3),
        ("key-budget-no-counter", 3),
        ("key-budget-allowed", None),
        ("key-budget-unverified", 3),
        ("key-budget-db-floor", None),
        ("key-budget-reset", None),
        ("key-budget-floor-unavailable", 3),
        ("user-budget", 3),
        ("user-budget-record", 3),
        ("user-budget-record-strict", 3),
        ("user-budget-record-strict-allowed", None),
        ("user-budget-allowed", None),
        ("user-budget-error", 3),
        ("user-budget-token-stricter", 3),
        ("user-budget-row-stricter", 3),
        ("fallback-user", 7),
        ("fallback-allowed", None),
    ],
)
def test_teamless_guard_keeps_access_and_budgets(
    modules, proxy_case, monkeypatch, restriction, reject
):
    from litellm.proxy._types import LiteLLM_UserTable
    from litellm.proxy.auth import auth_checks
    from litellm.types.proxy.auth.auth_checks import UserNotFoundError

    adapter, proxy = modules
    cb, wire, setup = proxy_case
    case = load("route/no-team-default-group.json")
    wire.reply = example(case["expect"]["reply"])
    if restriction.startswith("fallback-"):
        wire.reply["fallbacks"] = [{"model": "route-big"}]
    monkeypatch.setattr(
        cb,
        "_config",
        adapter.AdapterConfig(
            cb.config.service_url,
            cb.config.key_file,
            default_group="scope-not-team",
        ),
    )
    user_reads = []
    spend_reads = []
    agent_reads = []
    strict = restriction in {
        "user-budget-record-strict",
        "user-budget-record-strict-allowed",
    }

    async def lookup(**kwargs):
        assert kwargs["user_id_upsert"] is False
        user_reads.append(kwargs["user_id"])
        if restriction == "lookup-error":
            raise RuntimeError("synthetic user store failure")
        if restriction == "absent":
            raise UserNotFoundError(user_id=kwargs["user_id"])
        return LiteLLM_UserTable(
            user_id=kwargs["user_id"],
            models=[ALIAS]
            if restriction == "user"
            else [
                ALIAS,
                "route-small",
                *(["route-big"] if restriction == "fallback-allowed" else []),
            ],
            max_budget=(
                1.0
                if restriction.startswith("user-budget-record")
                or restriction == "user-budget-row-stricter"
                else 5.0
                if restriction == "user-budget-token-stricter"
                else None
            ),
        )

    async def read_counter(counter_key, fallback_spend):
        spend_reads.append(counter_key)
        if restriction == "user-budget-error":
            raise RuntimeError("synthetic spend lookup failure")
        if restriction in {"key-budget-unverified", "key-budget-db-floor"}:
            return 0.0, False
        if strict or restriction in {
            "key-budget-reset",
            "key-budget-floor-unavailable",
        }:
            return 0.0, True
        return (0.25 if restriction.endswith("-allowed") else 2.0), True

    async def read_floor(counter_key, **_kwargs):
        if restriction in {"key-budget-db-floor", "user-budget-record-strict-allowed"}:
            return 0.25
        if restriction == "key-budget-reset":
            assert counter_key == "spend:key:synthetic-key-id"
            return 0.0
        if restriction == "user-budget-record-strict":
            return 2.0
        return None

    async def agent(model, token, *_args):
        agent_reads.append((model, token.agent_id))
        if token.agent_id == "synthetic-agent":
            raise PermissionError("Agent cannot use the target")

    async def unexpected_team(**_kwargs):
        pytest.fail("A scope default must not trigger a team lookup")

    async def run():
        token = await setup(case)
        monkeypatch.setattr(proxy, "prisma_client", object())
        monkeypatch.setattr(auth_checks, "get_user_object", lookup)
        monkeypatch.setattr(auth_checks, "get_team_object", unexpected_team)
        monkeypatch.setattr(auth_checks, "can_agent_call_model", agent)
        monkeypatch.setattr(proxy, "_read_spend_counter_estimate", read_counter)
        monkeypatch.setattr(proxy, "_authoritative_floor_spend", read_floor)
        if restriction in {"key", "config-key", "key-alias"}:
            token.models = [ALIAS]
        if restriction == "config-key":
            token.config = {"model_list": []}
        if restriction == "key-alias":
            token.aliases = {"route-small": ALIAS}
        if restriction == "agent":
            token.agent_id = "synthetic-agent"
        if restriction.startswith("key-budget"):
            token.token = (
                None if restriction.endswith("no-counter") else "synthetic-key-id"
            )
            token.max_budget = 1.0
        if restriction == "key-budget-reset":
            token.spend = 2.0
        if restriction == "key-budget-floor-unavailable":
            token.spend = 0.5
        if strict:
            monkeypatch.setitem(
                proxy.general_settings, "fail_closed_budget_enforcement", True
            )
        if restriction.startswith("user-budget") and not restriction.startswith(
            "user-budget-record"
        ):
            token.user_max_budget = (
                5.0 if restriction == "user-budget-row-stricter" else 1.0
            )
        body = snapshot_hook_body(case["input"]["body"])
        try:
            out = await cb.async_pre_call_hook(token, None, body, "anthropic_messages")
            await cb.drain()
            [route] = wire.routes
            assert route["identity"]["group"] == "scope-not-team"
            key_denied = restriction in {"key", "config-key", "key-alias"}
            if key_denied:
                assert route["allowed_models"] == [ALIAS]
            assert (
                not user_reads
                if key_denied or restriction == "agent"
                else user_reads
                == [token.user_id] * (2 if restriction.startswith("fallback-") else 1)
            )
            if restriction == "agent":
                assert agent_reads == [("route-small", "synthetic-agent")]
            if restriction.startswith("key-budget") and not restriction.endswith(
                "no-counter"
            ):
                assert spend_reads and set(spend_reads) == {
                    "spend:key:synthetic-key-id"
                }
            elif restriction.startswith("user-budget"):
                assert spend_reads and set(spend_reads) == {
                    f"spend:user:{token.user_id}"
                }
            else:
                assert not spend_reads
            if reject is None:
                assert out["model"] == "route-small"
                assert out["fallbacks"] == wire.reply["fallbacks"]
                assert not wire.events
            else:
                assert out is body
                [(path, event)] = wire.events
                assert path == "/v1/outcome"
                assert event["kind"] == "apply_rejected"
                assert event["reject_check"] == reject
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize("number", range(1, 8))
def test_each_guard_accepts_valid_candidate(number, proxy_case):
    cb, wire, setup = proxy_case
    case = load(f"route/guard-{number}.json")
    reply = example(case["expect"]["reply"])
    assert isinstance(reply, dict)
    if number == 1:
        reply["model"] = "route-big"
    elif number == 2:
        case["input"]["allowed_models"].append("route-big")
    elif number == 3:
        reply["model"] = (
            "route-small"  # Explicit cap on another target does not restrict this group.
        )
    elif number == 4:
        case["given"].pop("guard")
    elif number == 5:
        assert isinstance(reply["patch"], list)
        reply["patch"].pop()
    elif number == 6:
        case["input"]["body"]["messages"][0]["role"] = "assistant"
    else:
        reply["fallbacks"] = [{"model": "route-small"}]
    wire.reply = reply

    async def run():
        token = await setup(case)
        try:
            result = await cb.async_pre_call_hook(
                token,
                None,
                snapshot_hook_body(case["input"]["body"]),
                "anthropic_messages",
            )
            assert result["model"] == reply["model"]
            assert result["fallbacks"] == reply["fallbacks"]
            await cb.drain()
            assert not wire.events
        finally:
            await cb.aclose()

    asyncio.run(run())


def test_missing_effective_cap_rejects_rewrite(proxy_case):
    cb, wire, setup = proxy_case
    case = load("route/guard-3.json")
    wire.reply = example(case["expect"]["reply"])

    async def run():
        token = await setup(case)
        token.team_member_model_max_budget = None
        body = case["input"]["body"]
        try:
            await assert_rejected(cb, token, body, wire, 3)
        finally:
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize(
    ("source", "covered", "reject"),
    [
        ("attachment", False, 4),
        ("attachment", True, None),
        ("key", False, 4),
        ("project", False, 4),
        ("team", False, 4),
        ("team", True, None),
        ("request", False, 4),
        ("request", True, None),
        ("unknown-policy", False, 4),
        ("unknown-version", False, 4),
        ("same-settings", True, None),
        ("different-settings", True, 4),
        ("caller-metadata-settings", True, None),
        ("stream-only", False, None),
        ("raw-scan", True, None),
    ],
)
def test_primary_requires_existing_guardrail_coverage(
    source, covered, reject, proxy_case, modules, monkeypatch, proxy_loop
):
    import httpx
    import litellm
    from litellm.integrations.custom_guardrail import CustomGuardrail
    from litellm.litellm_core_utils.logging_worker import GLOBAL_LOGGING_WORKER
    from litellm.proxy.policy_engine.attachment_registry import get_attachment_registry
    from litellm.proxy.policy_engine.policy_registry import get_policy_registry
    from litellm.types.guardrails import GuardrailEventHooks

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = keyword_case(wire)
    observed = []

    class Marker(CustomGuardrail):
        async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
            if self.should_run_guardrail(data, GuardrailEventHooks.pre_call):
                observed.append(
                    (
                        len(wire.provider),
                        self.get_guardrail_dynamic_request_body_params(data),
                        "guardrails" in data,
                    )
                )

    marker = Marker(
        guardrail_name="fixture-policy",
        event_hook=GuardrailEventHooks.pre_call,
        scan_raw_request=source == "raw-scan",
    )

    async def run():
        body = case["input"]["body"]
        entries: dict[str, list[object]] = (
            {ALIAS: ["fixture-policy"]} if covered else {}
        )
        if source.endswith("-settings"):
            entries = {
                ALIAS: [{"fixture-policy": {"extra_body": {"threshold": 10}}}],
                "route-small": [
                    {
                        "fixture-policy": {
                            "extra_body": {
                                "threshold": 10 if source == "same-settings" else 20,
                            }
                        }
                    },
                    {"fixture-policy": {"extra_body": {"threshold": 30}}},
                ],
            }
        if source == "caller-metadata-settings":
            body["metadata"] = {
                "guardrails": [{"fixture-policy": {"extra_body": {"threshold": 10}}}]
            }
        if source == "stream-only":
            marker.apply_stream_scope("streaming")
        if source in {"stream-only", "raw-scan"}:
            entries["route-small"] = ["fixture-policy"]
        token = await setup(case, guardrails=entries)
        monkeypatch.setattr(proxy, "premium_user", True)
        get_policy_registry().load_policies(
            {
                "fixture": {
                    "condition": {"model": "route-small"},
                    "guardrails": {"add": ["fixture-policy"]},
                }
            }
        )
        if source == "attachment":
            get_attachment_registry().load_attachments(
                [{"policy": "fixture", "models": ["route-small"]}]
            )
        elif source == "key":
            token.metadata["policies"] = ["fixture"]
        elif source in {"team", "project"}:
            setattr(token, f"{source}_metadata", {"policies": ["fixture"]})
        elif source == "request":
            body["policies"] = ["fixture"]
        elif source == "unknown-policy":
            body["policies"] = ["fixture-missing"]
        elif source == "unknown-version":
            body["policies"] = ["policy_fixture-missing"]
        monkeypatch.setattr(litellm, "callbacks", [cb, marker])
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            try:
                response = await client.post("/v1/messages", json=case["input"]["body"])
                assert response.status_code == 200, response.text
                assert [group for group, _ in wire.provider] == [
                    "route-small" if reject is None else "alias"
                ]
                settings = {"threshold": 10} if source.endswith("-settings") else {}
                assert observed == ([(0, settings, False)] if covered else [])
                await cb.drain()
                assert [
                    event["reject_check"]
                    for _, event in wire.events
                    if event["kind"] == "apply_rejected"
                ] == ([] if reject is None else [reject])
            finally:
                await GLOBAL_LOGGING_WORKER.stop(discard_pending=True)
                litellm.logging_callback_manager.remove_callback_from_all_lists(cb)
                litellm.logging_callback_manager.remove_callback_from_all_lists(marker)
                await cb.aclose()

    proxy_loop.run(run())


@pytest.mark.parametrize("hook", ["pre_call", "during_call", "post_call"])
@pytest.mark.parametrize("covered", [False, True])
def test_fallback_requires_enforced_guardrail_subset(
    hook, covered, proxy_case, modules, monkeypatch
):
    import litellm
    from litellm.integrations.custom_guardrail import CustomGuardrail
    from litellm.proxy.utils import check_and_merge_model_level_guardrails
    from litellm.types.guardrails import GuardrailEventHooks

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = keyword_case(wire)
    assert isinstance(wire.reply, dict)
    wire.reply["fallbacks"] = [{"model": "route-big"}]
    entries = {"route-big": ["fixture-deployment"]}
    if covered:
        entries[ALIAS] = ["fixture-deployment"]

    async def run():
        token = await setup(case, guardrails=entries)
        marker = CustomGuardrail(
            guardrail_name="fixture-deployment", event_hook=GuardrailEventHooks(hook)
        )
        monkeypatch.setattr(litellm, "callbacks", [cb, marker])
        body = case["input"]["body"]
        body = check_and_merge_model_level_guardrails(
            snapshot_hook_body(body), proxy.llm_router
        )
        if not covered:
            # The alias and the primary are both unguarded. Only the fallback needs it.
            assert "guardrails" not in body.get("metadata", {})
        original = deepcopy(body)
        try:
            result = await cb.async_pre_call_hook(
                token, None, body, "anthropic_messages"
            )
            await cb.drain()
            assert body == original
            if covered:
                assert (
                    result["metadata"]["guardrails"]
                    == original["metadata"]["guardrails"]
                )
                assert "guardrails" not in result
                assert result["fallbacks"] == [{"model": "route-big"}]
                assert not wire.events
            else:
                assert result is body
                assert [event["reject_check"] for _, event in wire.events] == [7]
        finally:
            await cb.aclose()

    asyncio.run(run())


def test_active_compression_suppression_rejects_rewrite(proxy_case):
    from litellm.proxy.guardrails.auto_router_compression import (
        _suppressed_compression_guardrails,
        suppressed_compression_guardrails,
    )

    cb, wire, setup = proxy_case
    case = keyword_case(wire)

    async def run():
        token = await setup(case)
        body = snapshot_hook_body(case["input"]["body"])
        stamp = _suppressed_compression_guardrails.set(
            frozenset({"fixture-compression"})
        )
        try:
            assert suppressed_compression_guardrails() == {"fixture-compression"}
            await assert_rejected(cb, token, body, wire, 4)
        finally:
            _suppressed_compression_guardrails.reset(stamp)
            await cb.aclose()

    asyncio.run(run())


@pytest.mark.parametrize(("group", "check"), [("route-small", 4), ("route-big", 7)])
@pytest.mark.parametrize("covered", [False, True])
def test_candidate_model_compression_requires_existing_coverage(
    group, check, covered, proxy_case, modules, monkeypatch
):
    import litellm
    from litellm.integrations.custom_guardrail import CustomGuardrail
    from litellm.proxy.guardrails.auto_router_compression import arm_pre_call
    from litellm.proxy.guardrails.guardrail_registry import guardrail_class_registry
    from litellm.types.guardrails import GuardrailEventHooks

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = keyword_case(wire)
    assert isinstance(wire.reply, dict)
    wire.reply["fallbacks"] = [{"model": "route-big"}]

    class FixtureCompressor(CustomGuardrail):
        pass

    async def run():
        token = await setup(case, compression_group=group)
        compressor = FixtureCompressor(
            guardrail_name="fixture-compression",
            event_hook=GuardrailEventHooks.pre_call,
        )
        monkeypatch.setitem(guardrail_class_registry, "headroom", FixtureCompressor)
        monkeypatch.setattr(litellm, "callbacks", [cb, compressor])
        body = snapshot_hook_body(case["input"]["body"])
        body["litellm_metadata"] = {
            "guardrails": ["fixture-compression"] if covered else []
        }
        direct = {**body, "model": group, "litellm_metadata": {}}
        await arm_pre_call(direct, proxy.llm_router)
        assert compressor.should_run_guardrail(direct, GuardrailEventHooks.pre_call)
        await arm_pre_call(body, proxy.llm_router)
        original = deepcopy(body)
        try:
            result = await cb.async_pre_call_hook(
                token, None, body, "anthropic_messages"
            )
            await cb.drain()
            assert body == original
            if covered:
                assert result["model"] == "route-small"
                assert result["fallbacks"] == [{"model": "route-big"}]
                assert result["litellm_metadata"]["guardrails"] == [
                    "fixture-compression"
                ]
                assert not wire.events
            else:
                assert result is body
                assert [event["reject_check"] for _, event in wire.events] == [check]
        finally:
            await cb.aclose()

    asyncio.run(run())


def test_unknown_guardrail_list_stops_at_first_name(proxy_case):
    cb, wire, setup = proxy_case
    case = keyword_case(wire)

    class CountedNames(list[str]):
        visited = 0

        def __iter__(self):
            for name in super().__iter__():
                self.visited += 1
                yield name

    async def run():
        token = await setup(case)
        names = CountedNames(f"unknown-fixture-{i}" for i in range(512))
        body = snapshot_hook_body(case["input"]["body"])
        body["litellm_metadata"] = {"guardrails": names}
        try:
            await assert_rejected(cb, token, body, wire, 4)
            assert names.visited == 1
        finally:
            await cb.aclose()

    asyncio.run(run())


def test_missing_original_policy_selection_rejects_rewrite(proxy_case):
    cb, wire, setup = proxy_case
    case = keyword_case(wire)

    async def run():
        token = await setup(case)
        body = case["input"]["body"]
        try:
            await assert_rejected(cb, token, body, wire, 4)
        finally:
            await cb.aclose()

    asyncio.run(run())


def test_context_window_fallback_cannot_leave_checked_groups(
    proxy_case,
    modules,
    monkeypatch,
    proxy_loop,
):
    import httpx
    import litellm

    cb, wire, setup = proxy_case
    _, proxy = modules
    case = keyword_case(wire)
    wire.status = {"route-small": 400}
    wire.error_message = "prompt is too long: 100 tokens > 10 maximum"

    async def run():
        await setup(case, context_window_fallbacks=[{"route-small": ["route-big"]}])
        monkeypatch.setattr(litellm, "callbacks", [cb])
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client:
            try:
                response = await client.post("/v1/messages", json=case["input"]["body"])
                assert [group for group, _ in wire.provider] == ["route-small"]
                assert response.status_code == 400
            finally:
                await close_proxy_callback(cb)

    proxy_loop.run(run())
