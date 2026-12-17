"""Exercise the adapter with the pinned proxy and synthetic HTTP boundaries."""

import asyncio
import base64
import hmac
import json
import os
import socket
import sys
from copy import deepcopy
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import version
from pathlib import Path
from threading import Condition, Thread
from types import SimpleNamespace
from uuid import UUID

import pytest
from test_fixtures_load import FIXTURES, example

ADAPTER_DIR = Path(__file__).resolve().parents[1]
KEY = b"test-key-not-secret"
NOW = 1700000000000
DECISION = "018bcfe5-6800-7000-8000-000000000002"
ALIAS = "router/auto"
CASES = sorted(path.stem for path in (FIXTURES / "route").glob("*.json"))


def load(path):
    return json.loads((FIXTURES / path).read_bytes())


def keyword_case(wire):
    case = load("route/keyword.json")
    wire.reply = example(case["expect"]["reply"])
    return case


async def assert_rejected(callback, token, body, wire, check):
    result = await callback.async_pre_call_hook(token, None, body, "anthropic_messages")
    assert result is body
    await callback.drain()
    [(path, event)] = wire.events
    assert (path, event["reject_check"]) == ("/v1/outcome", check)


async def close_proxy_callback(callback):
    import litellm
    from litellm.litellm_core_utils.logging_worker import GLOBAL_LOGGING_WORKER

    await GLOBAL_LOGGING_WORKER.stop(discard_pending=True)
    litellm.logging_callback_manager.remove_callback_from_all_lists(callback)
    await callback.aclose()


def receipt(route):
    tenant = route["identity"]["tenant"].encode()
    raw = (
        b"\x01"
        + bytes(32)
        + UUID(route["attempt_id"]).bytes
        + UUID(DECISION).bytes
        + bytes(8)
        + bytes([len(tenant)])
        + tenant
    )
    return (
        base64.urlsafe_b64encode(raw + hmac.digest(KEY, raw, "sha256")[:16])
        .rstrip(b"=")
        .decode()
    )


@pytest.fixture(scope="module")
def modules():
    with pytest.MonkeyPatch.context() as mp:
        lookup = socket.getaddrinfo
        connect = socket.socket.connect

        def loopback_lookup(host, *args, **kwargs):
            assert host in {"127.0.0.1", "::1", b"127.0.0.1", b"::1"}, (
                "non-loopback lookup"
            )
            return lookup(host, *args, **kwargs)

        def loopback_connect(sock, address):
            assert not isinstance(address, tuple) or address[0] in {
                "127.0.0.1",
                "::1",
            }, "non-loopback connection"
            return connect(sock, address)

        mp.setattr(socket, "getaddrinfo", loopback_lookup)
        mp.setattr(socket.socket, "connect", loopback_connect)
        mp.setenv("LITELLM_OFFLINE_MODE", "True")
        mp.setenv("LITELLM_LOCAL_MODEL_COST_MAP", "True")
        mp.setenv("DO_NOT_TRACK", "1")
        mp.setitem(sys.modules, "litellm_enterprise", None)
        mp.syspath_prepend(str(ADAPTER_DIR))
        import router_adapter as adapter
        from litellm.proxy import proxy_server as proxy

        assert version("litellm") == os.getenv("LITELLM_TEST_VERSION", "1.109.0")
        yield adapter, proxy


class Wire:
    def __init__(self):
        self.reply: dict | None = None
        self.routes = []
        self.events = []
        self._events_changed = Condition()
        self.provider = []
        self.provider_credentials = []
        self.provider_betas = []
        self.stream_provider = False
        self.status = {}
        self.error_message = "fixture error"
        self.last_receipt = None
        self.issued_receipts = set()

    async def wait_for_events(self, count):
        def wait():
            with self._events_changed:
                assert self._events_changed.wait_for(
                    lambda: len(self.events) >= count, timeout=5
                ), f"received {len(self.events)} of {count} expected events"

        await asyncio.to_thread(wait)

    def handle(self, path, headers, raw):
        body = json.loads(raw)
        if path in {"/v1/route", "/v1/outcome", "/v1/attempt"}:
            ts = headers["x-router-ts"]
            assert headers["x-router-contract"] == "2"
            assert (
                headers["x-router-sig"]
                == hmac.digest(
                    KEY, f"{ts}\nPOST\n{path}\n".encode() + raw, "sha256"
                ).hex()
            )
            if path == "/v1/route":
                self.routes.append(body)
                assert self.reply is not None
                if "status" in self.reply:
                    return self.reply["status"], {"error": self.reply["error"]}
                self.last_receipt = receipt(body)
                self.issued_receipts.add(self.last_receipt)
                return 200, {
                    **self.reply,
                    "decision_id": DECISION,
                    "receipt": self.last_receipt,
                }
            assert body["receipt"] in self.issued_receipts
            with self._events_changed:
                self.events.append((path, body))
                self._events_changed.notify_all()
            return 204, None
        assert path.endswith("/v1/messages")
        group = path.split("/")[1]
        self.provider.append((group, body))
        self.provider_betas.append(set(headers.get("anthropic-beta", "").split(",")))
        self.provider_credentials.append(
            (
                group,
                headers.get("Authorization") == "Bearer sk-ant-oat-TEST",
                headers.get("x-api-key") == "fixture-provider-not-secret",
                "oauth-2025-04-20" in headers.get("anthropic-beta", "").split(","),
            )
        )
        if status := self.status.get(group):
            return status, {
                "type": "error",
                "error": {"type": "api_error", "message": self.error_message},
            }
        if self.stream_provider and body.get("stream"):
            message = {
                "id": "msg_fixture",
                "type": "message",
                "role": "assistant",
                "model": body["model"],
                "content": [],
                "stop_reason": None,
                "usage": {"input_tokens": 4, "output_tokens": 0},
            }
            events = [
                ("message_start", {"message": message}),
                (
                    "content_block_start",
                    {"index": 0, "content_block": {"type": "text", "text": ""}},
                ),
                (
                    "content_block_delta",
                    {
                        "index": 0,
                        "delta": {"type": "text_delta", "text": "fixture response"},
                    },
                ),
                ("content_block_stop", {"index": 0}),
                (
                    "message_delta",
                    {
                        "delta": {"stop_reason": "end_turn", "stop_sequence": None},
                        "usage": {"output_tokens": 2},
                    },
                ),
                ("message_stop", {}),
            ]
            return 200, "".join(
                f"event: {kind}\ndata: {json.dumps({'type': kind, **fields})}\n\n"
                for kind, fields in events
            ).encode()
        return 200, {
            "id": "msg_fixture",
            "type": "message",
            "role": "assistant",
            "model": body["model"],
            "content": [{"type": "text", "text": "fixture response"}],
            "stop_reason": "end_turn",
            "usage": {"input_tokens": 4, "output_tokens": 2},
        }


@pytest.fixture
def wire():
    state = Wire()

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            status, body = state.handle(
                self.path,
                self.headers,
                self.rfile.read(int(self.headers["Content-Length"])),
            )
            streaming = isinstance(body, bytes)
            raw = (
                body
                if streaming
                else b""
                if body is None
                else json.dumps(body).encode()
            )
            self.send_response(status)
            self.send_header(
                "Content-Type", "text/event-stream" if streaming else "application/json"
            )
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def log_message(self, format, *args):
            pass

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        thread = Thread(target=server.serve_forever, kwargs={"poll_interval": 0.001})
        thread.start()
        try:
            yield state, f"http://127.0.0.1:{server.server_port}"
        finally:
            server.shutdown()
            thread.join()


@pytest.fixture(scope="module")
def proxy_loop():
    # LiteLLM's process-wide logging worker retains tasks on its owning loop.
    with asyncio.Runner() as runner:
        yield runner


@pytest.fixture
def proxy_case(modules, wire, tmp_path, monkeypatch, request):
    adapter, proxy = modules
    state, base = wire
    keyfile = tmp_path / "key"
    keyfile.write_bytes(KEY + b"\n")
    callback = adapter.RouterAdapter(
        adapter.AdapterConfig(base, str(keyfile)), wall_clock_ms=lambda: NOW
    )

    async def setup(
        case,
        *,
        guardrails=None,
        tagged_group=None,
        compression_group=None,
        credential_group=None,
        credential_headers=None,
        deployment_params=None,
        deployment_info=None,
        **router_options,
    ):
        import litellm
        from litellm.proxy import _types as types
        from litellm.proxy.auth import auth_checks
        from litellm.proxy.hooks.model_max_budget_limiter import (
            model_budget_spend_cache_key,
            team_member_budget_entity_id,
        )
        from litellm.proxy.policy_engine.attachment_registry import (
            get_attachment_registry,
        )
        from litellm.proxy.policy_engine.policy_registry import get_policy_registry
        from litellm.router import Router

        incoming = case["input"]
        who = incoming["identity"]
        team, user = who["group"], who["principal"]
        caps = {
            g: {"max_budget": 1.0, "budget_duration": "1d"}
            for g in case["given"].get("guard", {}).get("over_per_model_cap", [])
        }
        token = types.UserAPIKeyAuth(
            team_id=team,
            user_id=user,
            metadata={"tenant_id": who["tenant"]},
            team_member_model_max_budget=caps or None,
        )

        async def auth(request, api_key):
            return token

        async def spend(**_kwargs):
            return SimpleNamespace(spend=0.0)

        async def empty(**_kwargs):
            return []

        async def missing(**_kwargs):
            return None

        tables = SimpleNamespace(find_many=empty, find_unique=spend)
        absent = SimpleNamespace(find_many=empty, find_unique=missing)
        db = SimpleNamespace(
            # The latest auth checks read the app definition from the DB, even when unset.
            litellm_apptable=absent,
            litellm_appcustomerorgtable=absent,
            litellm_appcustomermembertable=absent,
            litellm_config=absent,
            litellm_teamtable=absent,
            litellm_projecttable=absent,
            litellm_verificationtoken=absent,
            litellm_customerorganizationtable=absent,
            litellm_customermembertable=absent,
            litellm_customerteamtable=absent,
            litellm_budgettable=absent,
            litellm_budgetwindowspend=tables,
            litellm_teammembership=tables,
            litellm_accessgrouptable=tables,
            litellm_modelaccessgroupbudgettable=tables,
        )
        monkeypatch.setattr(
            proxy, "prisma_client", SimpleNamespace(db=db, writer_db=db)
        )
        monkeypatch.setattr(proxy, "user_custom_auth", auth)
        guard = case["given"].get("guard", {})
        monkeypatch.setattr(
            proxy, "general_settings", guard.get("stream_usage_settings", {})
        )
        cache = proxy.user_api_key_cache
        if team:
            if auth_object := getattr(auth_checks, "AuthObject", None):
                team_key = auth_object.team(team)
                membership_key = auth_object.team_membership_reservation(
                    user_id=user, team_id=team
                )
            else:
                team_key = f"team_id:{team}"
                membership_key = auth_checks.team_membership_reservation_cache_key(
                    user_id=user, team_id=team
                )
            await cache.async_set_cache(
                key=team_key,
                value=types.LiteLLM_TeamTableCachedObj(
                    team_id=team, models=incoming["allowed_models"]
                ),
                model_type=types.LiteLLM_TeamTableCachedObj,
            )
            membership = {"user_id": user, "team_id": team}
            if caps:
                membership.update(
                    budget_id="fixture-budget",
                    litellm_budget_table={
                        "budget_id": "fixture-budget",
                        "model_max_budget": caps,
                    },
                )
            await cache.async_set_cache(
                key=membership_key,
                value=membership,
            )
        elif team is None:
            token.models = incoming["allowed_models"]
            monkeypatch.setattr(proxy, "prisma_client", None)
        for group in caps:
            spend_key = model_budget_spend_cache_key(
                types.Litellm_EntityType.TEAM_MEMBER,
                team_member_budget_entity_id(user, team),
                group,
                "1d",
            )
            await proxy.model_max_budget_limiter.dual_cache.async_set_cache(
                key=spend_key, value=1.5
            )
        # Recovery needs a model that stays off when thinking is omitted. Native
        # Claude 5 models fail this guard; never give their overrides these flags.
        synthetic_info = {
            "thinking_always_on": False,
            "thinking_on_by_default": False,
            "supports_adaptive_thinking": True,
            "supports_output_config": True,
        }
        deployments = [
            {
                "model_name": group,
                "litellm_params": {
                    "model": "openai/gpt-6.2-sol"
                    if group in guard.get("stream_options_models", [])
                    else "anthropic/synthetic-adaptive",
                    **(deployment_params or {}).get(group, {}),
                    "api_base": f"{base}/{label}",
                    "api_key": "fixture-provider-not-secret",
                    **(
                        {"extra_headers": credential_headers}
                        if credential_headers and label == "route-small"
                        else {}
                    ),
                    **(
                        {"guardrails": guardrails[group]}
                        if guardrails and group in guardrails
                        else {}
                    ),
                },
                "model_info": {
                    "id": label,
                    **(
                        {"client_credential": "anthropic"}
                        if label == credential_group
                        else {}
                    ),
                    "router_target": label != "alias",
                    "provider": "anthropic",
                    "domain": "other" if label == "route-other" else "anthropic",
                    **(
                        {}
                        if "model" in (deployment_params or {}).get(group, {})
                        or group in guard.get("stream_options_models", [])
                        else synthetic_info
                    ),
                    **(deployment_info or {}).get(group, {}),
                    "input_cost_per_token": 0.000001,
                    "output_cost_per_token": 0.000001,
                },
            }
            for group, label in [
                (ALIAS, "alias"),
                *(
                    (name, name)
                    for name in (
                        "route-small",
                        "route-big",
                        "route-other",
                        "route-peak",
                        "standin-group",
                    )
                ),
                *(
                    (name, name)
                    for name in incoming["allowed_models"]
                    if (
                        name.startswith("router/")
                        or name == incoming["requested_model"]
                    )
                    and name != ALIAS
                ),
            ]
        ]
        if tagged_group:
            extra = deepcopy(
                next(d for d in deployments if d["model_name"] == tagged_group)
            )
            extra["model_info"]["id"] += "-tagged"
            extra["litellm_params"]["tags"] = ["fixture-scan"]
            deployments.append(extra)
        if compression_group:
            marker = next(
                d for d in deployments if d["model_name"] == compression_group
            )
            marker["litellm_params"].update(
                model="auto_router/complexity_router",
                complexity_router_default_model="standin-group",
                auto_router_model_compression="fixture-compression",
            )
        router = Router(
            model_list=deployments,
            num_retries=0,
            disable_cooldowns=True,
            max_fallbacks=1,
            **router_options,
        )
        # The pinned LiteLLM router registers process-wide callbacks.
        request.addfinalizer(router.retire)
        monkeypatch.setattr(proxy, "llm_router", router)
        monkeypatch.setattr(proxy, "llm_model_list", deployments)
        monkeypatch.setattr(litellm, "callbacks", [callback])
        policies, attachments = get_policy_registry(), get_attachment_registry()
        policies.clear()
        attachments.clear()
        if groups := case["given"].get("guard", {}).get("pipelines"):
            policies.load_policies(
                {"fixture": {"pipeline": {"steps": [{"guardrail": "fixture"}]}}}
            )
            attachments.load_attachments([{"policy": "fixture", "models": groups}])
        return token

    return callback, state, setup


def snapshot_hook_body(body):
    from litellm.proxy.litellm_pre_call_utils import (
        refresh_proxy_server_request_body_snapshot,
    )

    body["proxy_server_request"] = {}
    refresh_proxy_server_request_body_snapshot(body)
    return body
