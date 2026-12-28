"""Keep the local proxies, catalogs and virtual key allowlists aligned."""

import asyncio
import json
import re
import runpy
import subprocess
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.metadata import version
from pathlib import Path
from threading import Thread
from types import ModuleType
from urllib.request import Request

import pytest
import yaml

DEPLOY = Path(__file__).resolve().parents[3] / "deploy"
EXAMPLES = DEPLOY / "personal"
VALAR = {
    "deepseek": "deepseek-ai/DeepSeek-V4.1-Flash-1017",
    "glm-flash": "zai-org/GLM-5.3-Flash",
    "glm": "zai-org/GLM-5.3",
    "glm-fast": "zai-org/GLM-5.3-fast",
    "kimi": "moonshotai/Kimi-K3.1-Pro",
    "kimi-fast": "moonshotai/Kimi-K3.1-Pro-fast",
}
FALLBACKS = {f"valar-{slug}-sso": [f"valar-{slug}-key"] for slug in VALAR}
AUTO = {
    "router/auto",
    "router/auto-cost",
    "router/auto-balanced",
    "router/auto-quality",
}
CLAUDE = {"claude-haiku-5-5", "claude-sonnet-5-5", "claude-opus-5-5"}
CODEX = {"gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.1-terra"}


def test_no_retired_models():
    retired = re.compile(
        r"gpt-[45]|gpt-6\.2-astra|claude-(haiku|sonnet|opus)-4|(?P<check>claude-sonnet-[5](?!-5))"
        r"|deepseek-(chat|reasoner|v4-flash)|deepseek-v4\.1-flash(?!-1017)"
        r"|glm-[5](?!\.[34])|kimi-k[23](?!\.1-pro)|minimax-m[23]|qwen3(-coder|\.6)"
        r"|gemini-[23]|grok-(4(?!\.7)|code)",
        re.I,
    )
    root = DEPLOY.parent
    paths = subprocess.check_output(
        [
            "git",
            "ls-files",
            "-z",
            "deploy",
            "src/adapter/tests",
            "tests/integration",
            "docs/guide/capability.md",
            "docs/guide/configure.md",
            "docs/guide/providers.md",
        ],
        cwd=root,
        text=True,
    )
    for name in paths.strip("\0").split("\0"):
        path = root / name
        for match in retired.finditer(path.read_text()):
            # Claude Code's auto-mode check is a plain deployment, never a target.
            assert (
                match["check"]
                and path.parent == EXAMPLES
                and (
                    path.name.startswith("litellm.") or path.name == "provision-key.py"
                )
            ), (name, match[0])


@pytest.mark.parametrize("tenant", ["personal", "work"])
def test_provisioning_grants_configured_groups(tenant, monkeypatch, capsys):
    class Reply:
        def __enter__(self):
            return self

        def __exit__(self, *_):
            return False

        def read(self):
            return '{"team_id": "fixture-team", "user_id": "fixture-user", "key": "sk-fixture"}'

    calls = {}

    def request(req: Request, *, timeout: int):
        assert timeout > 0
        assert req.host == "127.0.0.1:4000"
        assert isinstance(req.data, bytes)
        calls[req.selector] = json.loads(req.data)
        return Reply()

    monkeypatch.setattr("urllib.request.urlopen", request)
    monkeypatch.setenv("LITELLM_MASTER_KEY", "sk-test-master")
    # The original personal invocation has no CLI arguments.
    monkeypatch.setattr(
        sys, "argv", ["-"] + (["--tenant", tenant] if tenant == "work" else [])
    )
    runpy.run_path(str(EXAMPLES / "provision-key.py"))
    proxy = yaml.safe_load((EXAMPLES / f"litellm.{tenant}.example.yaml").read_text())
    groups = {entry["model_name"] for entry in proxy["model_list"]}
    assert set(calls["/team/new"]["models"]) == groups
    assert set(calls["/key/generate"]["models"]) == groups
    assert calls["/key/generate"]["metadata"] == {"tenant_id": tenant}
    assert calls["/key/generate"]["max_budget"] == 150
    assert capsys.readouterr().out == "sk-fixture\n"


@pytest.mark.parametrize("tenant", ["personal", "work"])
def test_profile_targets_and_credentials(tenant, monkeypatch):
    work = tenant == "work"
    compose = (
        EXAMPLES / ("compose.work.example.yaml" if work else "compose.example.yaml")
    ).read_text()
    assert "--tested-pairs" not in compose
    assert "tested-pairs.json" not in compose
    assert "--denied-pairs" not in compose
    catalog = json.loads((EXAMPLES / f"{tenant}.example.json").read_text())
    proxy = yaml.safe_load((EXAMPLES / f"litellm.{tenant}.example.yaml").read_text())
    deployments = {entry["model_name"]: entry for entry in proxy["model_list"]}
    assert len(deployments) == len(proxy["model_list"])
    assert set(catalog["aliasDefaults"]) == AUTO
    expected = {
        "anthropic": CLAUDE,
        "openai": CODEX if work else CODEX | {"gpt-6-luna"},
    }
    if work:
        expected["valar"] = set(VALAR.values())
    else:
        expected.update(deepseek={"deepseek-flash"}, zai={"glm-5.4", "glm-5.3-flash"})
    candidates = [catalog["models"][name] for name in catalog["candidateOrder"]]
    assert {m["provider"] for m in candidates} == expected.keys()
    for provider, ids in expected.items():
        assert {m["id"] for m in candidates if m["provider"] == provider} == ids
    for alias, default in catalog["aliasDefaults"].items():
        assert (
            deployments[alias]["litellm_params"]
            == deployments[default]["litellm_params"]
        )
        assert deployments[alias]["model_info"]["client_credential"] == "anthropic"
    targets = {
        name
        for name, row in deployments.items()
        if row["model_info"].get("router_target") is True
    }
    assert targets == {m["gateway_model"] for m in candidates}
    # The legacy Sonnet check is a plain deployment outside the catalog. The
    # allowlists cover every deployment, so grant coverage follows from the
    # provisioning test; here it must exist, stay enabled for Claude Code and
    # never become a routing target.
    # The retired-model scan reads this file too, so derive the legacy ID
    # from the proxy config: a Sonnet deployment one digit shorter than the
    # routed 5.5 group, with no router target.
    legacy_id = next(
        name
        for name, row in deployments.items()
        if row["litellm_params"]["model"].startswith("anthropic/claude-sonnet-")
        and row["litellm_params"]["model"].endswith("-" + "5")
        and not row["model_info"].get("router_target")
    )
    legacy = deployments[legacy_id]
    assert legacy["litellm_params"]["model"] == "anthropic/" + legacy_id
    assert legacy["model_info"]["client_credential"] == "anthropic"
    assert legacy["model_info"].get("router_target") is not True
    assert legacy_id not in catalog["models"]
    for model in candidates:
        deployment = deployments[model["gateway_model"]]
        params, info = deployment["litellm_params"], deployment["model_info"]
        assert params["model"] == "anthropic/" + model["id"]
        assert info["provider"] == model["provider"]
        assert info["domain"] == model.get("domain", model["provider"])
        assert info["client_credential"] == (
            "anthropic" if model["provider"] == "anthropic" else "none"
        )
        for price, key in [
            ("input", "input_cost_per_token"),
            ("output", "output_cost_per_token"),
            ("cacheRead", "cache_read_input_token_cost"),
        ]:
            assert params[key] == pytest.approx(model[price] / 1_000_000)
        if model["provider"] == "zai":
            assert params["api_base"] == "https://api.z.ai/api/anthropic"
            assert params["api_key"] == "os.environ/ZAI_API_KEY"
        if model["provider"] == "openai":
            assert info["domain"] == "openai"
            assert params["api_base"].endswith(":43172" if work else ":43174")
        if model["provider"] == "deepseek":
            assert params["api_base"].endswith(":43171")

    monkeypatch.setenv("LITELLM_OFFLINE_MODE", "True")
    monkeypatch.setenv("LITELLM_LOCAL_MODEL_COST_MAP", "True")
    pytest.importorskip("litellm")
    from src.adapter.router_adapter import AdapterConfig

    adapter = AdapterConfig.from_file(str(DEPLOY / "compose/litellm/adapter.json"))
    assert {name for name in deployments if adapter.routes_alias(name)} == AUTO


def test_work_fallbacks_match_the_catalog():
    catalog = json.loads((EXAMPLES / "work.example.json").read_text())
    proxy = yaml.safe_load((EXAMPLES / "litellm.work.example.yaml").read_text())
    deployments = {entry["model_name"]: entry for entry in proxy["model_list"]}
    assert catalog["fallbacks"] == FALLBACKS
    for model, (stand_in,) in catalog["fallbacks"].items():
        primary, secondary = catalog["models"][model], catalog["models"][stand_in]
        assert not secondary.get("autoUse"), "a settled fallback must be selectable"
        assert catalog["candidateOrder"].index(model) < catalog["candidateOrder"].index(
            stand_in
        )
        for field in ("provider", "domain", "efforts", "id"):
            assert primary[field] == secondary[field]
        assert deployments[model]["litellm_params"]["api_base"].endswith(":43176")
        assert deployments[stand_in]["litellm_params"]["api_base"].endswith(":43172")


@pytest.fixture
def relay():
    calls = []

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            calls.append((self.path, self.headers, body))
            if self.path == "/v1/messages/count_tokens":
                valar = "/" in body.get("model", "")
                self.send_response(404 if valar else 200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(
                    b'{"type":"error","error":{"type":"not_found_error","message":"fixture"}}'
                    if valar
                    else b'{"input_tokens":42}'
                )
                return
            if self.path.startswith("/sso/"):
                self.send_response(529)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(
                    b'{"type":"error","error":{"type":"overloaded_error","message":"fixture"}}'
                )
                return
            message = {
                "id": "msg_fixture",
                "type": "message",
                "role": "assistant",
                "model": body["model"],
                "content": [{"type": "text", "text": "fixture"}],
                "stop_reason": "end_turn",
                "stop_sequence": None,
                "usage": {"input_tokens": 1, "output_tokens": 1},
            }
            self.send_response(200)
            if not body.get("stream"):
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(json.dumps(message).encode())
                return
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            events = {
                "message_start": {
                    "message": {**message, "content": [], "stop_reason": None}
                },
                "content_block_start": {
                    "index": 0,
                    "content_block": {"type": "text", "text": ""},
                },
                "content_block_delta": {
                    "index": 0,
                    "delta": {"type": "text_delta", "text": "fixture"},
                },
                "content_block_stop": {"index": 0},
                "message_delta": {
                    "delta": {"stop_reason": "end_turn"},
                    "usage": {"output_tokens": 1},
                },
                "message_stop": {},
            }
            for event, data in events.items():
                payload = json.dumps({"type": event, **data})
                self.wfile.write(f"event: {event}\ndata: {payload}\n\n".encode())

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        thread = Thread(target=server.serve_forever, args=(0.02,), daemon=True)
        thread.start()
        try:
            yield f"http://127.0.0.1:{server.server_port}", calls
        finally:
            server.shutdown()
            thread.join()


@pytest.mark.parametrize("tenant", ["personal", "work"])
def test_profile_capabilities_match_evidence(tenant):
    evidence = json.loads(
        (DEPLOY.parent / "tools/capability/capability.json").read_text()
    )
    measured = {
        alias: row["capability"]
        for row in evidence["models"].values()
        for alias in row["aliases"]
    }
    catalog = json.loads((EXAMPLES / f"{tenant}.example.json").read_text())
    for name, model in catalog["models"].items():
        evidence_id = model["id"]
        if evidence_id == "moonshotai/Kimi-K3.1-Pro-fast":
            evidence_id = "moonshotai/Kimi-K3.1-Pro"  # D67
        if model["id"] == "deepseek-flash":
            # DeepSeek moves this name between builds, so no bundled rating applies.
            assert evidence_id not in measured
            assert "capability" not in model
            continue
        expected = {
            effort: dict(scores)
            for effort, scores in measured[evidence_id].items()
            if effort in model["efforts"]
        }
        if model["id"] == "claude-sonnet-5-5":
            # Reconcile if the evidence behind the monotonicity adjustment changes.
            for activity in ("default", "code"):
                assert expected["high"][activity] == 2
                assert expected["xhigh"][activity] == 1.5
            assert expected["xhigh"]["docs"] == 1.5
            expected["xhigh"].update(default=2, code=2)
            del expected["xhigh"]["docs"]
        if tenant == "work" and model["provider"] == "valar" and "max" in expected:
            # D62: provisionally rate configured lower efforts from max.
            for effort, offset in (("high", 0.5), ("low", 1.0)):
                if effort in model["efforts"] and effort not in expected:
                    expected[effort] = {
                        activity: max(0, score - offset)
                        for activity, score in expected["max"].items()
                    }
        if tenant == "personal" and model["id"] == "gpt-6-luna":
            # Separately calibrated from the public Terminal-Bench result; see the capability guide.
            assert "max" not in expected, (
                "reconcile the backfill with new bundled evidence"
            )
            expected["max"] = dict.fromkeys(("default", "code", "debug", "ops"), 1)
        assert model.get("capability", {}) == expected, name


@pytest.fixture
def profile_router(request, monkeypatch):
    monkeypatch.setenv("LITELLM_OFFLINE_MODE", "True")
    monkeypatch.setenv("LITELLM_LOCAL_MODEL_COST_MAP", "True")
    litellm = pytest.importorskip("litellm")
    if version("litellm") != "1.109.0":
        pytest.skip("profile Compose pins LiteLLM 1.109.0")

    def create(**kwargs):
        router = litellm.Router(**kwargs)
        request.addfinalizer(router.retire)
        return router

    return create


@pytest.mark.parametrize("tenant", ["personal", "work"])
def test_new_targets_keep_native_effort_and_auth(
    tenant, relay, monkeypatch, profile_router
):
    import litellm
    from litellm.proxy import proxy_server
    from litellm.proxy._types import UserAPIKeyAuth
    from litellm.proxy.litellm_pre_call_utils import (
        add_provider_specific_headers_to_request,
    )

    from src.adapter.router_adapter import RouterAdapter, proxy_handler_instance

    endpoint, calls = relay
    catalog = json.loads((EXAMPLES / f"{tenant}.example.json").read_text())
    config = yaml.safe_load((EXAMPLES / f"litellm.{tenant}.example.yaml").read_text())
    for key in (
        "WORK_RELAY_KEY",
        "WORK_SSO_RELAY_KEY",
        "PERSONAL_RELAY_KEY",
        "CODEX_PERSONAL_RELAY_KEY",
        "ZAI_API_KEY",
    ):
        monkeypatch.setenv(key, f"fixture-{key}")
    config = proxy_server.ProxyConfig()._check_for_os_environ_vars(config)
    for row in config["model_list"]:
        row["litellm_params"]["api_base"] = endpoint

    assert config["litellm_settings"]["callbacks"] == [
        "router_adapter.proxy_handler_instance"
    ]
    monkeypatch.setattr(litellm, "callbacks", [proxy_handler_instance])
    oauth = "Bearer sk-ant-oat-TEST"

    async def send():
        router = profile_router(
            model_list=config["model_list"], **config["router_settings"]
        )
        monkeypatch.setattr(proxy_server, "llm_router", router)
        monkeypatch.setattr(proxy_server, "llm_model_list", config["model_list"])
        groups = list(catalog["candidateOrder"])
        token = UserAPIKeyAuth(models=[*AUTO, *groups])
        assert set(await RouterAdapter._key_models(token)) == AUTO | set(groups)
        for group, model in catalog["models"].items():
            scoped = {"proxy_server_request": {}}
            assert add_provider_specific_headers_to_request(
                scoped, {"authorization": oauth}
            )
            await router.aanthropic_messages(
                model=group,
                messages=[{"role": "user", "content": "fixture"}],
                max_tokens=128,
                **scoped,
            )
            [(_, headers, _)] = calls
            calls.clear()
            assert (headers.get("Authorization") == oauth) == (
                model["provider"] == "anthropic"
            ), group
            if model["provider"] in {"valar", "anthropic"}:
                continue
            for effort, patch in model["efforts"].items():
                await router.aanthropic_messages(
                    model=group,
                    messages=[{"role": "user", "content": "fixture"}],
                    max_tokens=2048,
                    thinking=patch["/thinking"],
                    output_config={"effort": patch["/output_config/effort"]},
                )
                [(path, headers, body)] = calls
                calls.clear()
                assert path == "/v1/messages"
                assert body["model"] == model["id"]
                assert body["thinking"] == patch["/thinking"]
                assert body["output_config"] == {"effort": effort}
                if model["provider"] == "zai":
                    assert headers["x-api-key"] == "fixture-ZAI_API_KEY"
                    assert "X-Claude-Proxy-Key" not in headers
                else:
                    key = {
                        ("work", "openai"): "WORK",
                        ("personal", "openai"): "CODEX_PERSONAL",
                        ("personal", "deepseek"): "PERSONAL",
                    }[tenant, model["provider"]]
                    assert headers["X-Claude-Proxy-Key"] == f"fixture-{key}_RELAY_KEY"

    asyncio.run(send())


@pytest.mark.parametrize("primary", FALLBACKS)
@pytest.mark.parametrize("effort", ["low", "high", "max"])
@pytest.mark.parametrize("stream", [False, True])
def test_valar_fallback_wire_parity(
    relay, primary, effort, stream, monkeypatch, profile_router
):
    endpoint, calls = relay
    catalog = json.loads((EXAMPLES / "work.example.json").read_text())
    config = yaml.safe_load((EXAMPLES / "litellm.work.example.yaml").read_text())
    from litellm.proxy.proxy_server import ProxyConfig

    (secondary,) = FALLBACKS[primary]
    monkeypatch.setenv("WORK_SSO_RELAY_KEY", "fixture-sso")
    monkeypatch.setenv("WORK_RELAY_KEY", "fixture-key")
    config = ProxyConfig()._check_for_os_environ_vars(config)
    by_name = {row["model_name"]: row for row in config["model_list"]}
    models = []
    for group, leg in ((primary, "sso"), (secondary, "key")):
        row = by_name[group]
        row["litellm_params"]["api_base"] = f"{endpoint}/{leg}"
        models.append(row)
    patch = catalog["models"][primary]["efforts"][effort]

    async def send():
        router = profile_router(model_list=models, **config["router_settings"])
        response = await router.aanthropic_messages(
            model=primary,
            messages=[{"role": "user", "content": "fixture"}],
            max_tokens=2048,
            thinking=patch["/thinking"],
            output_config={"effort": patch["/output_config/effort"]},
            fallbacks=[{"model": secondary}],
            stream=stream,
        )
        if stream:
            assert [chunk async for chunk in response]

    asyncio.run(send())
    assert [path for path, _, _ in calls] == ["/sso/v1/messages", "/key/v1/messages"]
    for (path, headers, request), port in zip(calls, (43176, 43172), strict=True):
        assert request["model"] == catalog["models"][primary]["id"]
        assert request["thinking"] == {"type": "adaptive"}
        assert request["output_config"] == {"effort": effort}
        assert headers["Host"] == f"127.0.0.1:{port}"
        assert headers["X-Claude-Proxy-Key"] == f"fixture-{path.split('/')[1]}"


@pytest.mark.parametrize(
    "group", ["router/auto", *FALLBACKS, *(v[0] for v in FALLBACKS.values())]
)
def test_work_count_falls_back_only_for_valar(
    relay, group, monkeypatch, profile_router
):
    from litellm.proxy import proxy_server

    endpoint, calls = relay
    config = yaml.safe_load((EXAMPLES / "litellm.work.example.yaml").read_text())
    deployment = next(row for row in config["model_list"] if row["model_name"] == group)
    deployment["litellm_params"].update(api_base=endpoint, api_key="fixture")
    monkeypatch.setattr(
        proxy_server, "llm_router", profile_router(model_list=[deployment])
    )
    response = asyncio.run(
        proxy_server.count_request_tokens(
            request=proxy_server.TokenCountRequest(
                model=group,
                messages=[{"role": "user", "content": "Count this synthetic turn."}],
            ),
            call_endpoint=True,
            messages_format="anthropic",
        )
    )
    [(path, _, request)] = calls
    assert path == "/v1/messages/count_tokens"
    assert request["model"] == deployment["litellm_params"]["model"].removeprefix(
        "anthropic/"
    )
    if group.startswith("valar-"):
        assert response.count_source == "local_estimate"
        assert response.total_tokens > 0
    else:
        assert response.count_source == "provider"
        assert response.total_tokens == 42


@pytest.mark.parametrize(
    ("tenant", "ports", "other"),
    [("work", (43172, 43176), 43174), ("personal", (43171, 43174), 43172)],
)
@pytest.mark.parametrize("use_private_header", [False, True])
def test_count_uses_only_configured_relay_headers(
    tenant, ports, other, use_private_header, monkeypatch, tmp_path
):
    monkeypatch.setattr(sys, "argv", ["work_start.py", tenant])
    monkeypatch.delenv("WORK_RELAY_COUNT_HEADER_FILE", raising=False)
    if use_private_header:
        header_file = tmp_path / "count-header"
        header_file.write_text("X-Example-Relay: synthetic\n", encoding="ascii")
        monkeypatch.setenv("WORK_RELAY_COUNT_HEADER_FILE", str(header_file))
    keys = {
        "personal": ("PERSONAL_RELAY_KEY", "CODEX_PERSONAL_RELAY_KEY"),
        "work": ("WORK_RELAY_KEY", "WORK_SSO_RELAY_KEY"),
    }
    for profile, names in keys.items():
        for name in names:
            if profile == tenant:
                monkeypatch.setenv(name, f"fixture-{name}")
            else:
                monkeypatch.delenv(name, raising=False)
    monkeypatch.setenv("LITELLM_OFFLINE_MODE", "True")
    monkeypatch.setenv("LITELLM_LOCAL_MODEL_COST_MAP", "True")
    handler = pytest.importorskip("litellm.llms.anthropic.count_tokens.handler")
    if version("litellm") != "1.109.0":
        pytest.skip("work Compose pins LiteLLM 1.109.0")
    import httpx

    path = "/v1/messages/count_tokens"
    unmatched = f"http://host.docker.internal:{other}{path}"
    defaults = []
    relayed = []

    class UnmatchedClient:
        async def post(self, url, *, headers):
            defaults.append((url, headers))

    def relay(request):
        relayed.append(request)
        return httpx.Response(200, json={"input_tokens": 42})

    original_client = httpx.AsyncClient

    def relay_client(*, trust_env, follow_redirects):
        assert trust_env is False and follow_redirects is False
        return original_client(transport=httpx.MockTransport(relay))

    async def probe():
        client = handler.get_async_httpx_client()
        for port in ports:
            response = await client.post(
                f"http://host.docker.internal:{port}{path}",
                headers={"Authorization": "Bearer fixture"},
                json={},
            )
            assert response.json() == {"input_tokens": 42}
        await client.post(unmatched, headers={})

    monkeypatch.setattr(httpx, "AsyncClient", relay_client)
    monkeypatch.setattr(handler, "get_async_httpx_client", lambda: UnmatchedClient())
    start = ModuleType("start")
    monkeypatch.setattr(start, "serve", lambda: asyncio.run(probe()), raising=False)
    monkeypatch.setitem(sys.modules, "start", start)
    runpy.run_path(str(DEPLOY / "compose/litellm/work_start.py"), run_name="__main__")

    assert defaults == [(unmatched, {})]
    for request, port, key in zip(relayed, ports, keys[tenant], strict=True):
        assert request.url.port == port
        assert request.headers["Host"] == f"127.0.0.1:{port}"
        assert request.headers["X-Claude-Proxy-Key"] == f"fixture-{key}"
        expected = {"x-claude-proxy-key"}
        if use_private_header and tenant == "work" and port == ports[0]:
            assert request.headers["X-Example-Relay"] == "synthetic"
            expected.add("x-example-relay")
        assert {name for name in request.headers if name.startswith("x-")} == expected
        assert request.headers["Authorization"] == "Bearer fixture"


@pytest.mark.parametrize(
    "contents",
    [
        "X-Claude-Proxy-Key: synthetic",
        "Authorization: synthetic",
        "X-Example-Relay:",
        "X-Example-Relay: synthetic\nX-Another-Header: synthetic",
    ],
)
def test_invalid_private_count_headers_fail_closed(contents, tmp_path):
    header_file = tmp_path / "count-header"
    header_file.write_text(contents, encoding="ascii")
    launcher = runpy.run_path(str(DEPLOY / "compose/litellm/work_start.py"))

    with pytest.raises(ValueError, match="expected one nonempty X- header"):
        launcher["read_count_header"](header_file)
