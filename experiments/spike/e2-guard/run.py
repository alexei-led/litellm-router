"""E2 only: real pinned ASGI proxy, in-memory auth fixtures, loopback stubs."""

import asyncio
import json
import sys
from copy import deepcopy
from datetime import UTC, datetime
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import version
from threading import Thread
from types import SimpleNamespace
from typing import ClassVar


def loopback_only(event, args):
    if event == "socket.getaddrinfo":
        host = args[0]
    elif event in {"socket.connect", "socket.bind"} and isinstance(args[1], tuple):
        host = args[1][0]
    else:
        return
    if host not in {"127.0.0.1", "::1", b"127.0.0.1", b"::1"}:
        raise AssertionError("E2 only permits loopback IP networking")


sys.addaudithook(loopback_only)
# The PyPI proxy extra installs enterprise; exercise the deployment's OSS import path.
sys.modules["litellm_enterprise"] = None  # pyright: ignore[reportArgumentType]

import httpx
import litellm
from litellm.integrations.custom_logger import CustomLogger
from litellm.proxy import proxy_server as proxy
from litellm.proxy._types import (
    Litellm_EntityType,
    LiteLLM_TeamTableCachedObj,
    LiteLLM_UserTable,
    ProxyException,
    UserAPIKeyAuth,
)
from litellm.proxy.auth.auth_checks import (
    can_key_call_resolved_model,
    get_team_object,
    is_model_cost_zero,
    team_membership_reservation_cache_key,
)
from litellm.proxy.auth.fallback_budget import is_token_within_budget_for_model
from litellm.proxy.common_request_processing import (
    model_deployments_support_stream_options,
)
from litellm.proxy.hooks.model_max_budget_limiter import (
    model_budget_spend_cache_key,
    team_member_budget_entity_id,
)
from litellm.proxy.litellm_pre_call_utils import add_guardrails_from_policy_engine
from litellm.proxy.policy_engine.attachment_registry import get_attachment_registry
from litellm.proxy.policy_engine.policy_registry import get_policy_registry
from litellm.proxy.utils import check_and_merge_model_level_guardrails
from litellm.router import Router

ALIAS = "router/auto"
ALLOW = {
    "T1": [ALIAS],
    "T2": [ALIAS, "route-b", "route-c"],
    "denied": ["route-b"],
    "route-pipeline": [ALIAS, "route-b", "route-pipeline"],
    "route-other": [ALIAS, "route-b", "route-other"],
}
ROUTES = {
    ALIAS: ("A", "anthropic", "anthropic"),
    "route-b": ("B", "anthropic", "anthropic"),
    "route-c": ("C", "anthropic", "anthropic"),
    "route-pipeline": ("P", "anthropic", "anthropic"),
    "route-other": ("D", "vertex_ai", "anthropic"),
}
PATCH_PATHS = {
    "/thinking",
    "/thinking/type",
    "/thinking/budget_tokens",
    "/output_config/effort",
}
BODY = {
    "model": ALIAS,
    "max_tokens": 64,
    "messages": [
        {"role": "user", "content": [{"type": "text", "text": "morethink mock"}]}
    ],
}
BUDGET = {"route-c": {"max_budget": 1.0, "budget_duration": "1d"}}
BASE_REPLY = {
    "model": "route-b",
    "patch": [{"op": "set", "path": "/thinking", "value": {"type": "disabled"}}],
    "history": [{"op": "strip_keyword", "ordinal": 0, "keyword": "morethink"}],
    "fallbacks": [],
    "receipt": "fixture-receipt",
}


class MockWire(BaseHTTPRequestHandler):
    reply: ClassVar[dict | None] = None
    calls: ClassVar[list[dict]] = []
    provider: ClassVar[list[tuple[str, bytes]]] = []
    outcomes: ClassVar[list[dict]] = []

    def log_message(self, format, *args):
        pass

    def do_POST(self):
        raw = self.rfile.read(int(self.headers["Content-Length"]))
        if self.path == "/v1/route":
            self.calls.append(json.loads(raw))
            self.send_json(200, self.reply)
        elif self.path == "/v1/outcome":
            self.outcomes.append(json.loads(raw))
            self.send_response(204)
            self.end_headers()
        elif self.path in {f"/{name}/v1/messages" for name, _, _ in ROUTES.values()}:
            self.provider.append((self.path, raw))
            self.send_json(
                200,
                {
                    "id": "msg_mock",
                    "type": "message",
                    "role": "assistant",
                    "model": "mock",
                    "content": [{"type": "text", "text": "ok"}],
                    "stop_reason": "end_turn",
                    "usage": {"input_tokens": 1, "output_tokens": 1},
                },
            )
        else:
            self.send_error(404)

    def send_json(self, status, data):
        raw = json.dumps(data).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


async def target_check(model, data, token):
    router = proxy.llm_router
    assert router is not None
    deployments = router.registry().deployments(model_name=model, team_id=token.team_id)
    if not deployments or not all(
        (d.get("model_info") or {}).get("router_target") is True for d in deployments
    ):
        return 1
    try:
        await can_key_call_resolved_model(model, proxy.llm_model_list, token, router)
    except ProxyException:
        return 2
    if not await is_token_within_budget_for_model(
        model=model,
        valid_token=token,
        llm_router=router,
        team_member_model_budget_limiter=proxy.model_max_budget_limiter,
    ):
        return 3
    # A policy attachment (not deployment params) owns the stock pipeline in this fixture.
    candidate = {"model": model}
    await add_guardrails_from_policy_engine(candidate, "litellm_metadata", token)
    if candidate["litellm_metadata"].get("_guardrail_pipelines") or (
        "stream_options" in data
        and not model_deployments_support_stream_options(model, router, token.team_id)
    ):
        return 4
    return None


def valid_history(messages, op):
    if op["op"] == "strip_thinking":
        return all(
            0 <= i < len(messages) and messages[i]["role"] == "assistant"
            for i in op["ordinals"]
        )
    if op["op"] == "strip_keyword":
        last_user = max(i for i, m in enumerate(messages) if m["role"] == "user")
        first_text = next(
            (b["text"] for b in messages[last_user]["content"] if b["type"] == "text"),
            "",
        )
        return op["ordinal"] == last_user and (
            first_text == op["keyword"] or first_text.startswith(op["keyword"] + " ")
        )
    return False


async def guard(data, reply, token):
    check = await target_check(reply["model"], data, token)
    if check is not None:
        return check
    if any(op["path"] not in PATCH_PATHS for op in reply["patch"]):
        return 5
    if not all(valid_history(data["messages"], op) for op in reply["history"]):
        return 6
    for fallback in reply["fallbacks"]:
        model = fallback["model"]
        if (
            await target_check(model, data, token) is not None
            or ROUTES[model][1:] != ROUTES[reply["model"]][1:]
        ):
            return 7
    return None


class SpikeAdapter(CustomLogger):
    def __init__(self, wire):
        self.wire = wire

    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        if call_type != "anthropic_messages" or not data["model"].startswith("router/"):
            return data
        token = user_api_key_dict
        assert token.team_id is not None
        team = await get_team_object(
            token.team_id, proxy.prisma_client, proxy.user_api_key_cache
        )
        assert team.models == ALLOW[token.team_id]
        route = await self.wire.post(
            "/v1/route",
            json={
                "requested_model": data["model"],
                "allowed_models": team.models,
                "identity": {
                    "tenant": token.metadata["tenant_id"],
                    "group": token.team_id,
                    "principal": token.user_id,
                },
            },
        )
        reply = route.raise_for_status().json()
        if reply is None:
            return data
        check = await guard(data, reply, token)
        if check is not None:
            outcome = await self.wire.post(
                "/v1/outcome",
                json={
                    "kind": "apply_rejected",
                    "receipt": reply["receipt"],
                    "reject_check": check,
                },
            )
            assert outcome.status_code == 204
            return data
        # Only the accepted fixture's operations are implemented; this is not the Phase 2 adapter.
        result = {**data, "messages": deepcopy(data["messages"])}
        for op in reply["history"]:
            assert op["op"] == "strip_keyword"
            block = result["messages"][op["ordinal"]]["content"][0]
            block["text"] = block["text"].removeprefix(op["keyword"]).lstrip(" ")
        for op in reply["patch"]:
            assert (op["op"], op["path"]) == ("set", "/thinking")
            result["thinking"] = op["value"]
        if any(
            not model_deployments_support_stream_options(
                group, proxy.llm_router, token.team_id
            )
            for group in [
                reply["model"],
                *(entry["model"] for entry in reply["fallbacks"]),
            ]
        ):
            result.pop("stream_options", None)
        result["model"] = reply["model"]
        return check_and_merge_model_level_guardrails(
            result, proxy.llm_router, trust_client_model_info=False
        )


async def fixture_auth(request, api_key):
    team = request.headers["x-fixture-team"]
    return UserAPIKeyAuth(
        team_id=team,
        user_id=f"member-{team}",
        models=[],
        metadata={"tenant_id": "fixture"},
    )


class FixtureTables:
    async def find_many(self, **kwargs):
        return []

    async def find_unique(self, *, where, **kwargs):
        if "entity_type_entity_id_window_duration" in where:
            return SimpleNamespace(spend=0.0, window_start=datetime.now(UTC))
        assert where == {
            "user_id_team_id": {"team_id": "T2", "user_id": "member-T2"}
        }, where
        return SimpleNamespace(spend=0.0)


async def setup(base, wire):
    proxy.master_key = "fixture-not-a-credential"
    proxy.user_custom_auth = fixture_auth
    proxy.general_settings = {"custom_auth_run_common_checks": True}
    # Team lookups use the typed cache; stock auth still reads the spend floor.
    tables = FixtureTables()
    db = SimpleNamespace(
        litellm_teammembership=tables,
        litellm_accessgrouptable=tables,
        litellm_modelaccessgroupbudgettable=tables,
        litellm_budgetwindowspend=tables,
    )
    proxy.prisma_client = SimpleNamespace(db=db, writer_db=db)
    for team, models in ALLOW.items():
        user_id = f"member-{team}"
        await proxy.user_api_key_cache.async_set_cache(
            key=f"team_id:{team}",
            value=LiteLLM_TeamTableCachedObj(team_id=team, models=models),
            model_type=LiteLLM_TeamTableCachedObj,
        )
        await proxy.user_api_key_cache.async_set_cache(
            key=user_id,
            value=LiteLLM_UserTable(user_id=user_id),
            model_type=LiteLLM_UserTable,
        )
        membership: dict[str, object] = {"user_id": user_id, "team_id": team}
        if team == "T2":
            membership.update(
                budget_id="fixture-budget",
                litellm_budget_table={
                    "budget_id": "fixture-budget",
                    "max_budget": 20.0,
                    "model_max_budget": BUDGET,
                },
            )
        await proxy.user_api_key_cache.async_set_cache(
            key=team_membership_reservation_cache_key(user_id=user_id, team_id=team),
            value=membership,
        )
    deployments = [
        {
            "model_name": group,
            "litellm_params": {
                "model": f"{provider}/claude-sonnet-4-6",
                "api_base": f"{base}/{name}",
                "api_key": "fixture-not-a-credential",
            },
            "model_info": {
                "id": name,
                "router_target": group != ALIAS,
                "input_cost_per_token": 0.000001 if name == "A" else 0.000003,
                "output_cost_per_token": 0.000002,
            },
        }
        for group, (name, provider, _) in ROUTES.items()
    ]
    proxy.llm_model_list = deployments
    proxy.llm_router = Router(model_list=deployments, num_retries=0)
    for model in (ALIAS, "route-b", "route-c"):
        assert not is_model_cost_zero(model=model, llm_router=proxy.llm_router)
    litellm.callbacks.insert(0, SpikeAdapter(wire))
    get_policy_registry().load_policies(
        {
            "fixture-pipeline": {
                "pipeline": {"steps": [{"guardrail": "fixture-guardrail"}]},
            }
        }
    )
    get_attachment_registry().load_attachments(
        [{"policy": "fixture-pipeline", "models": ["route-pipeline"]}]
    )
    return model_budget_spend_cache_key(
        Litellm_EntityType.TEAM_MEMBER,
        team_member_budget_entity_id("member-T2", "T2"),
        "route-c",
        "1d",
    )


async def request(client, team, reply):
    MockWire.reply = reply
    MockWire.calls.clear()
    MockWire.provider.clear()
    MockWire.outcomes.clear()
    response = await client.post(
        "/v1/messages", json=BODY, headers={"x-fixture-team": team}
    )
    return response


async def run(base):
    assert version("litellm") == "1.109.0"
    print("LiteLLM 1.109.0", flush=True)
    async with (
        httpx.AsyncClient(base_url=base, trust_env=False, timeout=3) as wire,
        httpx.AsyncClient(
            transport=httpx.ASGITransport(app=proxy.app), base_url="http://fixture"
        ) as client,
    ):
        spend_key = await setup(base, wire)
        samples = {}
        for team, models in ALLOW.items():
            if team == "denied":
                continue
            response = await request(client, team, None)
            assert response.status_code == 200, response.text
            assert (
                len(MockWire.provider) == 1
                and MockWire.provider[0][0] == "/A/v1/messages"
            ), MockWire.provider
            samples[team] = MockWire.provider[0]
            assert not MockWire.outcomes
            assert MockWire.calls == [
                {
                    "requested_model": ALIAS,
                    "allowed_models": models,
                    "identity": {
                        "tenant": "fixture",
                        "group": team,
                        "principal": f"member-{team}",
                    },
                }
            ], MockWire.calls
        print(
            "PASS baselines: one A request per allowed team; team list and identity match",
            flush=True,
        )

        await proxy.model_max_budget_limiter.dual_cache.async_set_cache(
            key=spend_key, value=1.5
        )
        cases = [
            (1, "T2", {"model": "unknown"}),
            (1, "T2", {"model": ALIAS}),
            (2, "T1", {}),
            (3, "T2", {"model": "route-c"}),
            (4, "route-pipeline", {"model": "route-pipeline"}),
            (
                5,
                "T2",
                {
                    "patch": [
                        *BASE_REPLY["patch"],
                        {"op": "remove", "path": "/messages"},
                    ]
                },
            ),
            (
                6,
                "T2",
                {
                    "history": [
                        *BASE_REPLY["history"],
                        {"op": "strip_thinking", "ordinals": [0]},
                    ]
                },
            ),
            (7, "route-other", {"fallbacks": [{"model": "route-other"}]}),
        ]
        token = await fixture_auth(
            httpx.Request(
                "POST", "http://fixture", headers={"x-fixture-team": "route-other"}
            ),
            "",
        )
        assert await target_check("route-other", BODY, token) is None
        assert ROUTES["route-other"][1] != ROUTES["route-b"][1]
        for expected, team, changes in cases:
            response = await request(client, team, {**BASE_REPLY, **changes})
            assert response.status_code == 200, response.text
            assert MockWire.provider == [samples[team]], MockWire.provider
            assert len(MockWire.calls) == 1
            assert MockWire.outcomes == [
                {
                    "kind": "apply_rejected",
                    "receipt": "fixture-receipt",
                    "reject_check": expected,
                }
            ], MockWire.outcomes
            digest = sha256(MockWire.provider[0][1]).hexdigest()[:12]
            print(
                f"PASS check={expected} team={team} changes={list(changes)} HTTP 200 A=1 other=0 body_sha={digest}",
                flush=True,
            )

        await proxy.model_max_budget_limiter.dual_cache.async_set_cache(
            key=spend_key, value=0.5
        )
        for model in ("route-b", "route-c"):
            response = await request(client, "T2", {**BASE_REPLY, "model": model})
            assert response.status_code == 200 and not MockWire.outcomes, (
                response.text,
                MockWire.outcomes,
            )
            assert (
                len(MockWire.provider) == 1
                and MockWire.provider[0][0] == f"/{ROUTES[model][0]}/v1/messages"
            )
            provider_body = json.loads(MockWire.provider[0][1])
            assert provider_body["messages"][0]["content"][0]["text"] == "mock"
            assert provider_body["thinking"] == {"type": "disabled"}
            print(
                f"PASS accepted control: {model} served with edited history and thinking",
                flush=True,
            )

        response = await request(client, "denied", BASE_REPLY)
        error = response.json()["error"]
        assert (
            response.status_code == 403 and error["type"] == "team_model_access_denied"
        ), response.text
        assert not MockWire.calls and not MockWire.outcomes and not MockWire.provider
        print(
            "PASS denied alias: HTTP 403 team_model_access_denied route=0 outcome=0 provider=0",
            flush=True,
        )


def main():
    with ThreadingHTTPServer(("127.0.0.1", 0), MockWire) as server:
        thread = Thread(target=server.serve_forever)
        thread.start()
        try:
            asyncio.run(run(f"http://127.0.0.1:{server.server_port}"))
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    main()
