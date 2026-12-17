"""G0 checks against the running stack. Run serially and without other traffic."""

import json
import os
import subprocess
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from pathlib import Path
from time import monotonic, sleep
from urllib.error import HTTPError
from urllib.request import Request, urlopen
from uuid import uuid4

import pytest

ROOT = Path(__file__).resolve().parents[1]
PROJECT = os.environ.get("COMPOSE_PROJECT_NAME", "router-local")
REPLICAS = ("litellm-1", "litellm-2")
IDENTITY = {"user": "stub-user", "group": "team-t2"}


def command(*args):
    return subprocess.check_output(args, cwd=ROOT, text=True, timeout=20)


def compose(*args):
    return command("docker", "compose", *args)


def entries(service, marker):
    return [
        line.partition(marker)[2]
        for line in compose(
            "logs", "--no-color", "--no-log-prefix", service
        ).splitlines()
        if marker in line
    ]


def provider_snapshot(after=None):
    return json.loads(
        compose(
            "exec",
            "-T",
            "fake-provider",
            "python",
            "-c",
            "import sys, urllib.request; "
            "print(urllib.request.urlopen(sys.argv[1], timeout=2).read().decode())",
            "http://127.0.0.1:8000/_fixture/records"
            + (f"?after={after}" if after is not None else ""),
        )
    )


def provider_cursor():
    return provider_snapshot()["cursor"]


def provider_calls(after):
    return provider_snapshot(after)["records"]


def startup(replica):
    return json.loads(entries(replica, "G0 startup ")[-1])


@pytest.fixture(scope="session")
def ingress():
    address = compose("port", "ingress", "8080").strip()
    assert address.startswith("127.0.0.1:"), address
    return f"http://{address}"


def messages(
    ingress,
    text,
    *,
    model="router/auto",
    stream=False,
    headers=None,
    query="",
    tags=(),
    metadata=None,
):
    request = Request(
        ingress + "/v1/messages" + query,
        json.dumps(
            {
                "model": model,
                "max_tokens": 32,
                "messages": [{"role": "user", "content": text}],
                "stream": stream,
                **({"tags": tags} if tags else {}),
                **({"metadata": metadata} if metadata is not None else {}),
            }
        ).encode(),
        {
            "Content-Type": "application/json",
            "anthropic-version": "2023-06-01",
            **(headers or {}),
        },
    )
    try:
        reply = urlopen(request, timeout=10)
    except HTTPError as error:
        reply = error
    with reply:
        return reply.status, reply.headers, reply.read().decode()


def container(service):
    ident = compose("ps", "--all", "--quiet", service).strip()
    assert ident
    return ident


def inspect(ident, expression):
    return command("docker", "inspect", "--format", expression, ident).strip()


def sql(query):
    return compose(
        "exec",
        "-T",
        "postgres",
        "psql",
        "-U",
        "router",
        "-d",
        "router",
        "-qAt",
        "-v",
        "ON_ERROR_STOP=1",
        "-c",
        query,
    ).strip()


def test_g0_1_ingress_replaces_identity(ingress):
    before = {replica: len(entries(replica, "G0 identity ")) for replica in REPLICAS}
    for _ in REPLICAS:  # Consecutive calls go to different replicas.
        status, _, body = messages(
            ingress,
            "fixture G0.1",
            headers={
                "X-gateway-User": "forged-user",
                "x-GATEWAY-group": "forged-group",
            },
        )
        assert status == 200, body
    for replica in REPLICAS:
        seen = entries(replica, "G0 identity ")[before[replica] :]
        assert [json.loads(line) for line in seen] == [IDENTITY], replica


@pytest.mark.parametrize("query", ["", "?beta=true"])
def test_ingress_forwards_hints_and_query(ingress, query):
    before = {
        replica: len(entries(replica, "G0 client context ")) for replica in REPLICAS
    }
    hints = {"session": "fixture-session-A+1", "agent": "fixture-Agent-2"}
    for _ in REPLICAS:
        status, _, body = messages(
            ingress,
            "fixture client context",
            query=query,
            headers={
                "X-Claude-Code-Session-Id": hints["session"],
                "X-Claude-Code-Agent-Id": hints["agent"],
            },
        )
        assert status == 200, body
    expected = {
        name: sha256(value.encode()).hexdigest() for name, value in hints.items()
    }
    for replica in REPLICAS:
        seen = entries(replica, "G0 client context ")[before[replica] :]
        assert [json.loads(line) for line in seen] == [
            {**expected, "beta_query": bool(query)}
        ], replica


@pytest.mark.parametrize("field", ["user", "group"])
def test_proxy_rejects_duplicate_identity_header(field):
    # Send repeated headers from inside the trusted namespace. The key stays
    # in the ingress process environment, not in arguments or test output.
    before = provider_cursor()
    compose(
        "exec",
        "-T",
        "ingress",
        "python",
        "-c",
        """
import http.client
import json
import os
import sys

field = sys.argv[1]
body = json.dumps({"model": "router/auto", "messages": [{"role": "user", "content": "fixture duplicate"}], "max_tokens": 32}).encode()
for host in os.environ["PROXY_HOSTS"].split(","):
    conn = http.client.HTTPConnection(host, 4000, timeout=5)
    try:
        conn.putrequest("POST", "/v1/messages")
        conn.putheader("Authorization", "Bearer " + os.environ["LITELLM_MASTER_KEY"])
        conn.putheader("Content-Type", "application/json")
        conn.putheader("Content-Length", str(len(body)))
        conn.putheader("X-gateway-User", "stub-user")
        conn.putheader("X-gateway-Group", "team-t2")
        conn.putheader("x-gateway-" + field, "forged")
        conn.endheaders(body)
        assert conn.getresponse().status == 403, host
    finally:
        conn.close()
""",
        field,
    )
    assert not provider_calls(before)


def test_g0_2_only_ingress_has_network_and_key(ingress):
    for service in compose("config", "--services").splitlines():
        ident = container(service)
        env_names = inspect(
            ident, '{{range .Config.Env}}{{println (index (split . "=") 0)}}{{end}}'
        ).splitlines()
        assert ("LITELLM_MASTER_KEY" in env_names) == (
            service in ("ingress", *REPLICAS)
        ), service
        if service != "ingress":
            assert json.loads(inspect(ident, "{{json .HostConfig.PortBindings}}")) in (
                None,
                {},
            ), service
    for i, replica in enumerate(REPLICAS, 1):
        local_router = container(f"router-{i}")
        assert (
            inspect(local_router, "{{.HostConfig.NetworkMode}}")
            == f"container:{container(replica)}"
        )
        assert inspect(local_router, "{{.State.Health.Status}}") == "healthy"
        # A restarted proxy can be in a different namespace despite the same
        # container ID; confirm reachability from the proxy itself.
        compose(
            "exec",
            "-T",
            replica,
            "python",
            "-c",
            "from urllib.request import urlopen; "
            "urlopen('http://127.0.0.1:8787/readyz', timeout=2).close()",
        )
        network = f"{PROJECT}_proxy-{i}"
        members = json.loads(inspect(network, "{{json .Containers}}"))
        assert set(members) == {container("ingress"), container(replica)}, network
    # The provider shares the backend bridge, so this catches a proxy bound
    # to 0.0.0.0 instead of to the ingress-facing interface.
    compose(
        "exec",
        "-T",
        "fake-provider",
        "python",
        "-c",
        """
import socket

for host in ('litellm-1', 'litellm-2'):
    address = socket.gethostbyname(host)
    for port in (4000, 8787):
        try:
            connection = socket.create_connection((address, port), timeout=2)
        except ConnectionRefusedError:
            continue
        connection.close()
        raise AssertionError(f'{host}:{port} is reachable from the backend')
""",
    )
    for _ in REPLICAS:
        status, _, body = messages(ingress, "fixture G0.2")
        assert status == 200, body
    with pytest.raises(HTTPError, match="404"):
        urlopen(Request(ingress + "/team/new", b"{}"), timeout=5)


def test_g0_3_callback_and_guardrail_order(ingress):
    before = {replica: len(entries(replica, "G0 hook ")) for replica in REPLICAS}
    for _ in REPLICAS:
        status, _, body = messages(ingress, "fixture G0.3")
        assert status == 200, body
    allowed_prefix = {
        "litellm.proxy.hooks.model_max_budget_limiter._PROXY_VirtualKeyModelMaxBudgetLimiter"
    }
    for replica in REPLICAS:
        order = startup(replica)["callbacks"]
        print(replica, "litellm.callbacks:", order)
        adapter = order.index("router_adapter.RouterAdapter")
        flex = next(
            i for i, name in enumerate(order) if name.endswith(".GatewayHookStub")
        )
        assert set(order[:adapter]) <= allowed_prefix
        assert adapter < flex
        guardrails = [
            i for i, name in enumerate(order) if name.endswith(".TraceGuardrail")
        ]
        assert len(guardrails) == 2 and all(i > flex for i in guardrails)
        hooks = entries(replica, "G0 hook ")[before[replica] :]
        print(replica, "pre-call order:", hooks)
        assert hooks == [
            "gateway-hook-stub",
            "fixture-sequential",
            "fixture-parallel",
        ]


def test_g0_4_every_routed_alias_has_a_nonzero_price():
    for replica in REPLICAS:
        info = startup(replica)
        assert info["version"] == "1.109.0" and info["premium"] is False
        assert set(info["prices"]) == {"router/auto", "router/pin-high"}
        assert all(
            i > 0 and o > 0 for prices in info["prices"].values() for i, o in prices
        )
        print(replica, "startup price check:", info["prices"])


def test_g0_5_no_team_key_router_settings_or_priority_queue(ingress):
    for table in ("LiteLLM_TeamTable", "LiteLLM_VerificationToken"):
        assert (
            sql(
                f'''SELECT count(*) FROM "{table}" WHERE router_settings IS NOT NULL AND router_settings::text NOT IN ('{{}}', 'null')'''
            )
            == "0"
        )
    for replica in REPLICAS:
        info = startup(replica)
        assert info["default_priority"] is None
        # v1.109.0 only consults x-litellm-priority for these route types
        # (proxy/common_request_processing.py:2566-2572).
        assert "anthropic_messages" not in info["scheduled_route_types"]
    start = provider_cursor()
    priorities = ("255", "1", "not-an-integer")

    def send(priority):
        status, headers, body = messages(
            ingress,
            f"fixture G0.5 priority={priority}",
            headers={"x-litellm-priority": priority},
        )
        assert status == 200, body
        assert "x-litellm-request-prioritization-used" not in headers

    with ThreadPoolExecutor(max_workers=len(priorities)) as pool:
        for _ in pool.map(send, priorities):
            pass
    calls = provider_calls(start)
    # Separate replica workers can race regardless of priority. Match the
    # requests by content, not by an assumed global order of arrivals.
    assert sorted(call["body"]["messages"][0]["content"] for call in calls) == sorted(
        f"fixture G0.5 priority={priority}" for priority in priorities
    )
    assert all("priority" not in call["body"] for call in calls)


def router_records(service, kind):
    return [
        json.loads(line)
        for line in compose(
            "logs", "--no-color", "--no-log-prefix", service
        ).splitlines()
        if line.startswith(f'{{"type":"{kind}",')
    ]


def test_g0_6_pipeline_targets_are_rejected(ingress):
    routers = ("router-1", "router-2")

    # The fixture keyword selects the micro tier without classifier advice.
    text = "nothink fixture G0.6"

    def send_pair(*, model="router/auto", tags=(), applied=False):
        before = {s: len(entries(s, "G0 route ")) for s in REPLICAS}
        start = provider_cursor()
        for _ in REPLICAS:
            status, headers, body = messages(
                ingress,
                text,
                model=model,
                headers={
                    "x-claude-code-session-id": uuid4().hex,
                    "x-claude-code-agent-id": "g0-pipeline-check",
                },
                tags=tags,
                # A pipeline on the direct target can add an empty metadata
                # object. Supply the same native field on both inputs instead
                # of normalizing the observed provider JSON.
                metadata={"user_id": "g0-fixture"},
            )
            assert status == 200, body
            assert ("x-router-decision" in headers) == applied, (model, tags)
        traces = {}
        for replica in REPLICAS:
            seen = entries(replica, "G0 route ")[before[replica] :]
            assert len(seen) == 1, (replica, model, tags, seen)
            traces[replica] = json.loads(seen[0])
        calls = provider_calls(start)
        assert [call["path"] for call in calls] == ["/A/v1/messages"] * 2
        return traces, [call["body"] for call in calls]

    no_pipelines = {model: [] for model in ("router/auto", "route-small", "route-big")}
    for trace in send_pair(applied=True)[0].values():
        assert trace == {
            "model": "route-small",
            "fallbacks": [{"model": "route-big"}],
            "pipelines": no_pipelines,
        }

    # The live resolver must find the named pipeline only on the selected
    # candidate. A failed policy lookup can yield the same rejection code.
    for tag, target, check in (
        ("g0-primary-pipeline", "route-small", 4),
        ("g0-fallback-pipeline", "route-big", 7),
    ):
        # Same request body except for the ingress model name. The non-router
        # name short-circuits the adapter and uses the same fake deployment.
        baseline, baseline_bodies = send_pair(model="route-small", tags=(tag,))
        for replica, trace in baseline.items():
            assert trace["model"] == "route-small" and trace["fallbacks"] in (
                None,
                [],
            ), (tag, replica, trace)
        before = {s: len(router_records(s, "outcome")) for s in routers}
        traces, bodies = send_pair(tags=(tag,))
        expected_pipelines = {
            **no_pipelines,
            target: [["fixture-target-pipeline", ["fixture-sequential"]]],
        }
        for replica, trace in traces.items():
            assert trace["pipelines"] == expected_pipelines, (tag, replica, trace)
            assert trace["model"] == "router/auto" and trace["fallbacks"] in (
                None,
                [],
            ), (tag, replica, trace)
        assert bodies == baseline_bodies

        # A fallback's failed target check is reported as check 7 on the wire.
        for router in routers:
            deadline = monotonic() + 5
            while True:
                outcomes = [
                    record["reject_check"]
                    for record in router_records(router, "outcome")[before[router] :]
                    if record["kind"] == "apply_rejected"
                ]
                if outcomes or monotonic() >= deadline:
                    break
                sleep(0.1)  # The adapter and sidecar both write events asynchronously.
            assert outcomes == [check], (tag, router, outcomes)
            print(router, tag, "apply_rejected", check)


def test_g0_7_denied_alias_never_reaches_hook_or_provider(ingress):
    assert all(
        startup(replica)["custom_auth_run_common_checks"] is True
        for replica in REPLICAS
    )
    start = provider_cursor()
    before = {replica: entries(replica, "G0 hook ") for replica in REPLICAS}
    for _ in REPLICAS:
        status, _, body = messages(ingress, "fixture G0.7", model="router/pin-high")
        assert (
            status == 403
            and json.loads(body)["error"]["type"] == "team_model_access_denied"
        ), body
    assert not provider_calls(start)
    assert all(entries(replica, "G0 hook ") == before[replica] for replica in REPLICAS)


def test_fake_provider_stream_and_cache_usage(ingress):
    start = provider_cursor()
    ids = []
    for stream in (False, False, True, True):
        status, headers, body = messages(ingress, "fixture stream usage", stream=stream)
        assert status == 200, body
        if stream:
            assert headers["content-type"].startswith("text/event-stream")
            events = [
                json.loads(line.removeprefix("data: "))
                for line in body.splitlines()
                if line.startswith("data: ")
            ]
            assert events[-1]["type"] == "message_stop"
            assert events[0]["type"] == "message_start"
            message = events[0]["message"]
        else:
            message = json.loads(body)
        assert message["usage"]["cache_creation_input_tokens"] == 3
        assert message["usage"]["cache_read_input_tokens"] == 2
        ids.append(message["id"])
    assert len(set(ids)) == 4, ids
    assert [call["path"] for call in provider_calls(start)] == ["/A/v1/messages"] * 4


def test_seed_refreshes_fixture_settings_without_resetting_spend():
    # Shadow the real tables for this connection only; leave live fixtures alone.
    tables = ("LiteLLM_TeamTable", "LiteLLM_UserTable", "LiteLLM_TeamMembership")
    setup = "".join(
        f'CREATE TEMP TABLE "{t}" (LIKE public."{t}" INCLUDING ALL);' for t in tables
    )
    seed = (ROOT / "litellm" / "seed.sql").read_text()
    stale = """
UPDATE "LiteLLM_TeamTable" SET models = '{stale}', max_budget = 1, spend = 7;
UPDATE "LiteLLM_UserTable" SET user_role = 'stale', spend = 8;
UPDATE "LiteLLM_TeamMembership" SET budget_id = 'stale', spend = 9;
"""
    check = """
SELECT t.models[1], t.max_budget, t.spend, u.user_role, u.spend, m.budget_id IS NULL, m.spend
FROM "LiteLLM_TeamTable" t
JOIN "LiteLLM_TeamMembership" m USING (team_id)
JOIN "LiteLLM_UserTable" u USING (user_id);
"""
    assert (
        sql(setup + seed + stale + seed + check)
        == "router/auto|100|7|internal_user|8|t|9"
    )


def test_networks_block_egress():
    for network in ("proxy-1", "proxy-2", "backend"):
        ident = f"{PROJECT}_{network}"
        assert inspect(ident, "{{.Internal}}") == "true"
        options = json.loads(inspect(ident, "{{json .Options}}"))
        assert options["com.docker.network.bridge.gateway_mode_ipv4"] == "isolated"
    assert set(json.loads(inspect(f"{PROJECT}_client", "{{json .Containers}}"))) == {
        container("ingress")
    }
    status = compose(
        "exec", "-T", "ingress", "python", "-c", "print(open('/proc/1/status').read())"
    )
    fields = dict(line.split(":", 1) for line in status.splitlines() if ":" in line)
    assert fields["Uid"].split() == ["65532"] * 4
    assert int(fields["CapBnd"], 16) == 0
    # TEST-NET-1, not a real provider. There is no default route to it.
    probe = """
import errno
import socket

try:
    connection = socket.create_connection(('192.0.2.1', 443), timeout=1)
except OSError as error:
    assert error.errno == errno.ENETUNREACH, error
else:
    connection.close()
    raise AssertionError('unexpected route outside the Compose networks')
"""
    for service in ("ingress", *REPLICAS, "fake-provider"):
        compose("exec", "-T", service, "python", "-c", probe)
