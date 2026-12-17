"""Access the disposable Compose stack without publishing backend ports."""

import base64
import json
import os
import re
import subprocess
from contextlib import contextmanager
from hashlib import sha256
from pathlib import Path
from time import monotonic, sleep

ROOT = Path(__file__).resolve().parents[3]
COMPOSE = ROOT / "deploy" / "compose"
ROUTERS = ("router-1", "router-2")
PROXIES = ("litellm-1", "litellm-2")
CLASSIFIERS = ("classifier-1", "classifier-2")


def until(read, *, timeout=8):
    deadline = monotonic() + timeout
    while True:
        value = read()
        if value:
            return value
        if monotonic() >= deadline:
            raise AssertionError(
                "fixture condition did not become true before the deadline"
            )
        sleep(0.05)


class LiteLLMCompose:
    def __init__(self):
        self.env = os.environ.copy()
        compose_files = self.env.get("COMPOSE_FILE", str(COMPOSE / "compose.yaml"))
        self.env["COMPOSE_FILE"] = os.pathsep.join(
            (compose_files, str(ROOT / "tests/integration" / "compose.yaml"))
        )

    def start(self, *, control):
        self.env["ROUTER_CONFORMANCE"] = "control" if control else "routed"
        self.compose(
            "up",
            "--build",
            "--force-recreate",
            "--renew-anon-volumes",
            "--wait",
            "--wait-timeout",
            "180",
            timeout=600,
        )
        # The fixture uses real team admission, not the proxy master token's privileges.
        self.sql(
            """UPDATE "LiteLLM_TeamTable" SET models = ARRAY[
                'router/auto','route-small','route-big','route-other','router/conformance-openai',
                'router/auto-cost','router/auto-balanced','router/auto-quality','router/pin-medium'
            ] WHERE team_id = 'team-t2'"""
        )
        address = self.compose("port", "ingress", "8080").strip()
        assert address.startswith("127.0.0.1:"), "fixture ingress must bind to loopback"
        self.ingress = f"http://{address}"

    def compose(self, *args, timeout=45):
        return subprocess.check_output(
            ("docker", "compose", *args),
            cwd=COMPOSE,
            env=self.env,
            text=True,
            timeout=timeout,
        )

    def sql(self, statement):
        return self.compose(
            "exec",
            "-T",
            "postgres",
            "psql",
            "-U",
            "router",
            "-d",
            "router",
            "-v",
            "ON_ERROR_STOP=1",
            "-c",
            statement,
        )

    def fixture_http(self, service, port, action, script=None):
        return json.loads(
            self.compose(
                "exec",
                "-T",
                service,
                "python",
                "-c",
                "import sys, urllib.request; "
                "request = urllib.request.Request(sys.argv[1], "
                "sys.argv[2].encode() if len(sys.argv) == 3 else None, "
                "{'Content-Type': 'application/json'}); "
                "print(urllib.request.urlopen(request, timeout=3).read().decode())",
                f"http://127.0.0.1:{port}/_fixture/{action}",
                *(() if script is None else (json.dumps(script),)),
            )
        )

    def provider(self, action, script=None):
        return self.fixture_http("fake-provider", 8000, action, script)

    def classifier_script(self, settings):
        for replica in CLASSIFIERS:
            self.fixture_http(replica, 11434, "script", settings)

    def classifier_counts(self):
        counts = [
            self.fixture_http(replica, 11434, "counts") for replica in CLASSIFIERS
        ]
        return {name: sum(row[name] for row in counts) for name in counts[0]}

    def release_classifier(self, headers):
        proxy = headers.get("x-fixture-proxy")
        assert proxy in PROXIES, "fixture response did not identify its proxy"
        replica = CLASSIFIERS[PROXIES.index(proxy)]
        self.fixture_http(replica, 11434, "release", {})

    def script(self, overrides):
        self.provider_cursor = self.provider("script", overrides)["cursor"]

    def release(self):
        self.provider("release", {})

    def await_calls(self):
        return until(self.calls)

    def calls(self):
        records = self.provider(f"records?after={self.provider_cursor}")["records"]
        return [{k: v for k, v in row.items() if k != "seq"} for row in records]

    def logs(self, *services):
        return self.compose("logs", "--no-color", "--no-log-prefix", *services)

    def records(self):
        return [
            json.loads(line)
            for line in self.logs(*ROUTERS).splitlines()
            if line.startswith('{"type":')
        ]

    def await_record(self, decision, kind):
        return until(
            lambda: next(
                (
                    r
                    for r in self.records()
                    if r["type"] == kind and r["decision_id"] == decision
                ),
                None,
            )
        )

    def await_stream(self, decision, *, billing):
        def read():
            events = self.stream_observations(decision)
            if "iterator" in events and (not billing or "billing" in events):
                return events

        return until(read)

    def stream_observations(self, decision):
        observations = {}
        for line in self.logs(*PROXIES).splitlines():
            if not line.startswith("conformance stream "):
                continue
            event = json.loads(line.removeprefix("conformance stream "))
            if event["decision"] == decision:
                name = event["event"]
                if name.startswith("outcome_enqueued:"):
                    assert name not in observations, f"duplicate {name}"
                observations[name] = event["value"]
        return observations

    def counters(self):
        totals = {}
        prefix = "conformance counters "
        for proxy in PROXIES:
            for line in reversed(self.logs(proxy).splitlines()):
                if line.startswith(prefix):
                    for name, count in json.loads(line.removeprefix(prefix)).items():
                        totals[name] = totals.get(name, 0) + count
                    break
        return totals

    def passthroughs(self):
        return self.counters().get("unverified_alias_passthrough", 0)

    def wait(self, check):
        return until(check)

    def scope_hash(self, session, child="main"):
        ident = f"tenant-a\x1fteam-t2\x1fstub-user\x1f{session}\x1f{child}"
        return sha256(ident.encode()).hexdigest()

    def await_scope_decision(self, session, child="main"):
        scope_hash = self.scope_hash(session, child)
        return until(
            lambda: next(
                (
                    r
                    for r in self.records()
                    if r["type"] == "decision" and r["scope_hash"] == scope_hash
                ),
                None,
            )
        )

    def await_attempts(self, decision, count):
        def read():
            rows = [
                r
                for r in self.records()
                if r["type"] == "attempt" and r["decision_id"] == decision
            ]
            if len(rows) >= count:
                return rows

        return until(read)

    def state(self, session, child="main"):
        key = "rr:s:{" + self.scope_hash(session, child) + "}"
        return json.loads(
            self.compose("exec", "-T", "redis", "redis-cli", "--json", "HGETALL", key)
        )

    def clear_holds(self):
        self.compose(
            "exec",
            "-T",
            "redis",
            "redis-cli",
            "DEL",
            *(
                f"rr:h:tenant-a:m:{model}"
                for model in ("route-small", "route-big", "route-other")
            ),
        )

    def log_privacy_violation(self, canaries):
        keys = [
            line.split("=", 1)[1]
            for line in (COMPOSE / ".env").read_text().splitlines()
        ]
        keys.append((COMPOSE / "secrets" / "router-hmac").read_text().strip())
        checks = [
            (value, f"client-{index:03d}", ", ".join(sorted(cases)))
            for index, (value, cases) in enumerate(canaries.items(), 1)
        ]
        checks.extend(
            (value, f"key-{index:03d}", "fixture setup")
            for index, value in enumerate(keys, 1)
        )
        checks = [
            (value, json.dumps(value, ensure_ascii=False)[1:-1], canary_id, cases)
            for value, canary_id, cases in checks
        ]
        line_numbers = {}
        for line in self.compose("logs", "--no-color").splitlines():
            prefix = re.match(r"^([\w.-]+) *\| ?", line)
            source = prefix[1] if prefix else "compose"
            message = line[prefix.end() :] if prefix else line
            number = line_numbers[source] = line_numbers.get(source, 0) + 1
            for value, escaped, canary_id, cases in checks:
                if value in message or escaped in message:
                    return f"Log privacy violation: {source}:{number}; {canary_id}; case(s): {cases}"
            for match in re.finditer(
                r"(?<![\w-])[A-Za-z0-9_-]{120,291}(?![\w-])", message
            ):
                candidate = match[0]
                if len(candidate) % 4 == 1:
                    continue
                decoded = base64.urlsafe_b64decode(
                    candidate + "=" * (-len(candidate) % 4)
                )
                if decoded[:1] == b"\x01" and decoded[73] == len(decoded) - 90:
                    return f"Log privacy violation: {source}:{number}; receipt-envelope; case: unknown"
        return None

    @contextmanager
    def fault(self, name):
        services = {"redis_down": ("redis",), "classifier_down": CLASSIFIERS}.get(
            name, ROUTERS
        )
        if name == "service_slow":
            self.compose("pause", *services)
            try:
                yield
            finally:
                self.compose("unpause", *services)
        else:
            self.compose("stop", "-t", "1", *services)
            try:
                yield
            finally:
                self.compose(
                    "up", "-d", "--no-deps", "--wait", "--wait-timeout", "25", *services
                )
