"""Join the probe, router JSONL and the minimum spend columns, not prompt logs."""

import json
import subprocess
from dataclasses import dataclass, field
from decimal import Decimal
from hashlib import sha256
from time import monotonic, sleep
from uuid import UUID, uuid4

from .scenarios import TIERS

# Match deploy/compose/litellm/config.yaml, not provider labels in the catalog.
FIXTURE_LEGS = {"route-small": "A", "route-big": "B", "route-other": "C"}


class Failed(Exception):
    """Only static diagnostics and checked numbers may reach the terminal."""


def require(ok, why):
    if not ok:
        raise Failed(why)


def docker(*args):
    return subprocess.check_output(
        ("docker", *args), stderr=subprocess.DEVNULL, text=True, timeout=10
    )


class Evidence:
    def __init__(self, project: str, local: bool, limit: Decimal):
        self.project = project
        self.replicas = (1, 2) if local else (1,)
        self.limit = limit
        self.sessions: dict[str, UUID] = {}
        self.scopes: dict[str, UUID] = {}
        self.seen: set[str] = set()
        for i in self.replicas:
            require(
                "e2e observer ready" in self.logs("litellm", i), "observer not ready"
            )

    def session(self):
        session = uuid4()
        self.sessions[sha256(str(session).encode()).hexdigest()] = session
        return session

    def logs(self, service, i):
        return docker("logs", f"{self.project}-{service}-{i}-1").splitlines()

    def spend(self):
        # Query every session each time. A completed decision can accrue late
        # charges; only suppress already printed rows *after* reconciliation.
        ids = ",".join(f"'{session}'" for session in self.sessions.values())
        sql = f"""SELECT json_build_object(
            'request_id', request_id, 'session', session_id, 'call_id', litellm_call_id,
            'decision_id', metadata #>> '{{spend_logs_metadata,decision_id}}',
            'attempt_id', metadata #>> '{{spend_logs_metadata,attempt_id}}',
            'alias', metadata #>> '{{spend_logs_metadata,requested_model}}',
            'group', model_group, 'status', status, 'cost', spend::text)
            FROM "LiteLLM_SpendLogs" WHERE session_id IN ({ids}) ORDER BY "startTime", request_id"""
        output = docker(
            "exec",
            f"{self.project}-postgres-1",
            "psql",
            "-XAt",
            "-U",
            "router",
            "-d",
            "router",
            "-c",
            sql,
        )
        return [json.loads(line) for line in output.splitlines()]

    def remaining(self):
        return check_budget(self.spend(), self.limit)

    def snapshot(self):
        probes, records = [], []
        for i in self.replicas:
            lines = self.logs("litellm", i)
            started = sum(
                line.removeprefix("e2e start ") in self.sessions
                for line in lines
                if line.startswith("e2e start ")
            )
            finished = [
                p
                for line in lines
                if line.startswith("e2e {")
                and (p := json.loads(line[4:]))["session"] in self.sessions
            ]
            for probe in finished:
                check_post(probe)
                require(probe["watermark"] is not None, "observer queue failure")
            router = [
                json.loads(line)
                for line in self.logs("router", i)
                if line.startswith('{"type":')
            ]
            # On a fresh test stack the queue watermark is the number of
            # JSONL records this replica must deliver before we judge absence.
            if started != len(finished) or any(
                len(router) < p["watermark"] for p in finished
            ):
                return []
            probes.extend(finished)
            records.extend(router)
        rows = self.spend()
        check_budget(rows, self.limit)
        return join(probes, rows, records)

    def collect(self, session, count):
        deadline = monotonic() + 35
        while True:
            joined = self.snapshot()
            new = [item for item in joined if item[0]["request_id"] not in self.seen]
            if new:
                # /compact has internal requests but emits no assistant message.
                require(
                    not count or len(new) == count,
                    "unexpected or missing Messages request",
                )
                require(
                    all(row["session"] == str(session) for row, _, _ in new),
                    "late request from earlier scenario",
                )
                self.seen.update(row["request_id"] for row, _, _ in new)
                return new
            require(
                monotonic() < deadline, "incomplete observer / decision / spend join"
            )
            sleep(1)

    def observed_spend(self):
        rows = self.spend()
        return spend_total(rows)

    def finish(self):
        joined = self.snapshot()
        require(
            joined and {r["request_id"] for r, _, _ in joined} == self.seen,
            "final evidence changed",
        )
        return sum(Decimal(r["cost"]) for r, _, _ in joined)


def spend_total(rows):
    costs = [Decimal(row["cost"]) for row in rows]
    require(all(c.is_finite() and c >= 0 for c in costs), "invalid spend")
    return sum(costs, Decimal(0))


def check_budget(rows, limit):
    remaining = limit - spend_total(rows)
    require(remaining >= 0, "spend exceeded --max-usd")
    return remaining


def check_post(probe):
    require(probe["status"] == 200, "gateway HTTP failure")
    require(
        len(probe["posts"]) == 1,
        "missing native post or upstream retry (including thinking-off)",
    )
    post = probe["posts"][0]
    if "ingress_roles" in probe:
        require(
            probe["ingress_roles"] == probe.get("projected_roles"),
            "projection changed ingress message roles",
        )
        post["ingress_roles"] = probe["ingress_roles"]
    require(post.get("status") == 200, "provider HTTP failure")
    require(post["valid_thinking"], "thinking outside assistant message")
    require(post["paired"], "unpaired or failed provider tool result")
    require(probe.get("stopped"), "missing message_stop or stream error")
    require(probe.get("decision_id"), "unrouted request")


def join(probes, rows, records):
    calls = {p["decision_id"]: p["posts"][0] for p in probes}
    ids = {r["decision_id"] for r in rows}
    require(
        len(calls) == len(probes) and len(ids) == len(rows),
        "duplicate request or retry",
    )
    require(
        all(r["status"] == "success" for r in rows), "unsuccessful LiteLLM spend row"
    )
    decisions = {}
    for r in records:
        if r.get("decision_id") not in ids:
            continue
        if r["type"] == "decision":
            require(r["decision_id"] not in decisions, "duplicate router decision")
            decisions[r["decision_id"]] = r
        elif r["type"] == "outcome" and r["kind"] == "success":
            raise Failed("unexpected streamed success outcome")
        else:
            raise Failed("failed attempt or rejected route")
    # The pinned stream does not settle a success outcome (§7.3).
    # Wait for the decision and spend for every observed Messages stream.
    if ids != calls.keys() or ids != decisions.keys():
        return []
    result = []
    for row in rows:
        key = row["decision_id"]
        require(row["attempt_id"] == decisions[key]["attempt_id"], "mismatched attempt")
        call_id = decisions[key].get("call_id")
        require(not call_id or call_id == row["call_id"], "mismatched LiteLLM call ID")
        result.append((row, decisions[key], calls[key]))
    return result


def reset(decision):
    return (
        decision["primary_reason"] == "lineage_reset"
        or "lineage_reset" in decision["secondary_reasons"]
    )


@dataclass
class History:
    anchor: tuple[str, str] | None = None
    start: int = 0
    fixture_contents: dict[str, str] = field(default_factory=dict)

    def check_fixture(self, post, group):
        expected = FIXTURE_LEGS.get(group)
        require(
            expected and post.get("leg") == expected, "wrong fake provider destination"
        )
        contents = post["contents"]
        require(
            contents.keys() == set(post["tools"]), "missing fixture tool fingerprints"
        )
        for key, digest in contents.items():
            require(
                self.fixture_contents.setdefault(key, digest) == digest,
                "changed fixture tool content",
            )

    def check(self, decision, post, provider, domain):
        if reset(decision):
            self.anchor = None
        route = (provider, domain)
        if self.anchor and (
            post["results"] or decision["point"] not in ("new_ask", "spawn")
        ):
            require(self.anchor == route, "provider or domain changed in open loop")
        # Native streams do not settle a fingerprint (§4). Only the current
        # run can justify retained thinking, not a previous visit to A (§7.4).
        if self.anchor != route:
            self.start = post["assistants"]
        require(
            all(self.start <= n < post["assistants"] for n in post["thinking"]),
            "foreign or unknown thinking block",
        )
        self.anchor = route


def check_scope(decision, expected, session, scopes, *, agent=False):
    scope = decision["scope_hash"]
    require(
        scope and scope != "0" * 64 and decision["primary_reason"] != "no_scope",
        "unscoped router decision",
    )
    require(expected is None or scope == expected, "main scope changed")
    require(agent or decision["point"] != "spawn", "spawn in ordinary session")
    require(
        scopes.setdefault(scope, session) == session, "scope reused by another session"
    )
    return scope


def report(turn, ask, alias, catalog, row, decision, post, history, *, fixture=False):
    require(row["alias"] == alias, "launcher did not use the scenario alias")
    selected = decision["selected"]
    require(selected and selected["alias"] in catalog["models"], "unknown selection")
    name, effort = selected["alias"], selected["effort"]
    model = catalog["models"][name]
    group = catalog["aliasDefaults"][alias] if row["group"] == alias else row["group"]
    require(group == model["gateway_model"], "served group differs from decision")
    provider = model["provider"]
    scope_history = history.setdefault(decision["scope_hash"], History())
    scope_history.check(decision, post, provider, model.get("domain") or provider)
    if fixture:
        scope_history.check_fixture(post, group)
    mode = (
        alias.split("auto-")[1] if "auto-" in alias else catalog.get("mode", "balanced")
    )
    rating = decision["rating"] or {}
    activity, tier = rating.get("act", "-"), rating.get("tier", "-")
    notes = []
    if (
        ask.activity
        and decision["point"] in ("new_ask", "spawn")
        and activity != ask.activity
    ):
        notes.append(f"expected {ask.activity}")
    cap = model.get("capability", {}).get(effort)
    if isinstance(cap, dict):
        cap = cap.get(activity, cap.get("default"))
    if cap is None:
        notes.append("no capability")
    elif tier in TIERS:
        target = min(
            3,
            max(
                0,
                TIERS.index(tier) + {"quality": 0.5, "balanced": 0, "cost": -0.5}[mode],
            ),
        )
        if cap < target:
            notes.append(f"cap {cap} < {target}")
    print(
        turn,
        activity,
        tier,
        mode,
        name,
        model["provider"],
        effort or "-",
        decision["primary_reason"],
        post["status"],
        Decimal(row["cost"]),
        "; ".join(notes),
        sep="\t",
        flush=True,
    )
    return model["provider"]
