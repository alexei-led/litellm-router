"""Assert outcomes from the captured HTTP trace and replay the same mutations in Redis."""

import argparse
import csv
import gzip
import json
import secrets
from collections import Counter, defaultdict
from pathlib import Path
from statistics import median

import redis


def check(events, loops, pairs_path):
    scopes = defaultdict(list)
    pins = {}
    for row in events:
        session = row["session"]
        scopes[session].append(row)
        if row["event"] == "state":
            pin = row["snapshot"].get("pin")
            if pins.get(session) != pin:
                assert (
                    row["op"]["kind"] == "success"
                    and row["result"]["effect"] == "settled"
                ), row
                pins[session] = pin
    natural_margins = []
    with pairs_path.open("w", newline="") as output:
        pairs = csv.writer(output, delimiter="\t", lineterminator="\n")
        pairs.writerow(
            [
                "loop",
                "route_k1_ns",
                "success_k_ns",
                "route_minus_success_ms",
                "continuation_group",
            ]
        )
        for session, rows in scopes.items():
            if not session.startswith("natural-") and session not in {
                "forced",
                "fallback",
                "fallback-race",
                "reverse",
            }:
                continue
            routes = {r["count"]: r for r in rows if r["event"] == "route"}
            expected = {
                r["count"]: r["fingerprint"] for r in rows if r["event"] == "client"
            }
            outcomes = {
                r["attempt"]: r
                for r in rows
                if r["event"] == "outcome" and r["kind"] == "success"
            }
            assert set(routes) == set(expected) == {1, 3} and len(outcomes) == 2, (
                session
            )
            for count, route in routes.items():
                outcome = outcomes[route["attempt"]]
                assert outcome["output_fingerprint"] == expected[count], (
                    session,
                    count,
                    outcome,
                )
                assert outcome["response_shape"] == "ModelResponse", outcome
                assert all(outcome["served"].values()), outcome
            route, success = routes[3]["ns"], outcomes[routes[1]["attempt"]]["ns"]
            continuation_group = outcomes[routes[3]["attempt"]]["served"]["model_group"]
            delta = (route - success) / 1e6
            pairs.writerow(
                [session, route, success, f"{delta:.6f}", continuation_group]
            )
            if session.startswith("natural-"):
                natural_margins.append(delta)
                assert continuation_group == "route-b", session
            if session in {"forced", "reverse", "fallback-race"}:
                assert delta < 0, (session, delta)
            if session in {"forced", "reverse"}:
                assert continuation_group == "route-b", (session, continuation_group)
    assert len(natural_margins) == loops
    print(
        f"Natural: {sum(gap < 0 for gap in natural_margins)}/{loops} route-first; "
        f"route minus success ms min/median/max = {min(natural_margins):.3f}/{median(natural_margins):.3f}/{max(natural_margins):.3f}"
    )
    print(
        f"Fingerprints: {2 * (loops + 4)}/{2 * (loops + 4)} matched client SSE (ordered tools / text)"
    )

    for session in (
        "fallback",
        "fallback-race",
        "failure",
        "reject",
        "duplicate",
        "overlap",
        "reverse",
        "forced",
    ):
        rows = scopes[session]
        by = defaultdict(list)
        for r in rows:
            by[r["event"]].append(r)
        snapshots = [r["snapshot"] for r in by["state"]]
        results = [r["result"] for r in by["state"]]
        providers = [(r["arm"], r["status"]) for r in by["provider"]]
        settled = [r["effect"] for r in results if "effect" in r]
        outcomes = [(r["seq"], r["kind"]) for r in by["outcome"]]
        print(
            f"{session}: provider={providers}; outcomes={outcomes}; effects={settled}; final pin={snapshots[-1].get('pin')}"
        )
        match session:
            case "fallback" | "fallback-race":
                assert providers[:2] == [("a", 529), ("b", 200)]
                assert len(by["attempt"]) == 1
                attempt = by["attempt"][0]
                print(
                    "  failed-hop hook:",
                    {
                        k: attempt.get(k)
                        for k in (
                            "model_group",
                            "model_id",
                            "model_arg",
                            "fallback_depth",
                            "status",
                            "upstream_status",
                            "error_class",
                        )
                    },
                )
                success = next(
                    r for r in by["outcome"] if r["seq"] == 1 and r["kind"] == "success"
                )
                assert success["served"]["model_group"] == "route-b", success
                assert [kind for seq, kind in outcomes if seq == 1] == [
                    "failure",
                    "success",
                ], outcomes
                continuation = by["route"][1]
                expected_group = (
                    "route-a" if continuation["ns"] < success["ns"] else "route-b"
                )
                assert providers[-1] == (expected_group[-1], 200)
                assert snapshots[-1]["pin"]["m"] == expected_group
                if session == "fallback-race":
                    assert expected_group == "route-a"
                    assert settled == ["retained", "settled", "stale"]
            case "failure":
                assert (
                    providers == [("b", 400)]
                    and settled == ["retained"]
                    and "pin" not in snapshots[-1]
                )
                assert snapshots[-1] == snapshots[-2]
            case "reject":
                assert providers == [("a", 200)] and settled == ["rejected"]
                assert (
                    by["outcome"][0]["reject_check"] == 1 and not snapshots[-1]["pend"]
                )
                assert (
                    not set(snapshots[-1]) & {"pin", "rate"}
                    and not snapshots[-1]["prov"]
                )
            case "duplicate":
                assert (
                    settled == ["settled", "unknown"] and snapshots[-1] == snapshots[-2]
                )
            case "overlap":
                conflict = next(
                    r for r in by["state"] if r["result"].get("mode") == "conflict"
                )
                assert conflict["op"]["model"] == "route-a"
                assert conflict["op"]["attempt"] not in conflict["snapshot"]["pend"]
                assert [r["replica"] for r in by["route"]] == ["1", "1", "2"]
                assert providers == [("b", 200)] * 3
                assert all(
                    snapshot.get("pin", {}).get("m", "route-b") == "route-b"
                    for snapshot in snapshots
                )
            case "reverse" | "forced":
                assert outcomes == [(2, "success"), (1, "success")], outcomes
                assert settled == ["settled", "stale"] and snapshots[-1]["pin"] == {
                    "m": "route-b",
                    "seq": 2,
                }
                assert snapshots[-1]["prov"] == snapshots[-2]["prov"]


def replay(events, redis_port):
    client = redis.Redis(host="127.0.0.1", port=redis_port, socket_timeout=5)
    source = Path(__file__).with_name("state.lua").read_text()
    script = client.register_script(source)
    states = [row for row in events if row["event"] == "state"]
    run_id = secrets.token_hex(8)
    last = {}
    models = Counter()
    keys = set()
    try:
        print(f"Redis: {client.info('server')['redis_version']}")
        for row in states:
            session, op = row["session"], row["op"]
            for mode in ("pending", "literal"):
                key = f"e3:{run_id}:{mode}:{{{session}}}"
                keys.add(key)
                observed = json.loads(script(keys=[key], args=[json.dumps(op), mode]))
                if mode == "pending":
                    assert observed == {
                        "result": row["result"],
                        "snapshot": row["snapshot"],
                    }, (row, observed)
                elif (
                    op["action"] == "begin"
                    and op["lineage"]["c"] == 3
                    and not op["ask"]
                    and observed["result"]["model"] != row["result"]["model"]
                ):
                    models[
                        "natural" if session.startswith("natural-") else session
                    ] += 1
                last[mode, session] = observed["snapshot"]
        assert last["literal", "reject"]["rate"] == "missing-group"
        assert models["forced"] == models["reverse"] == 1
        print(
            f"Pending-first: {len(states)}/{len(states)} Lua results and snapshots match the in-memory trace"
        )
        print(
            f"Draft pin-first route divergences: {dict(models)}; draft rejection retains rate={last['literal', 'reject']['rate']}"
        )
    finally:
        if keys:
            client.delete(*keys)
        client.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("events", type=Path)
    parser.add_argument("--pairs", type=Path, required=True)
    parser.add_argument("--redis-port", type=int, required=True)
    parser.add_argument("--loops", type=int, default=200)
    args = parser.parse_args()
    opener = gzip.open if args.events.suffix == ".gz" else open
    with opener(args.events, "rt", encoding="utf-8") as trace:
        events = [json.loads(line) for line in trace]
    check(events, args.loops, args.pairs)
    replay(events, args.redis_port)


if __name__ == "__main__":
    main()
