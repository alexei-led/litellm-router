"""Summarize paired R1 timings and report missing or mismatched evidence."""

import argparse
import csv
import gzip
import json
import math
from collections import Counter, defaultdict
from hashlib import sha256
from pathlib import Path

POINT_LIMITS = {"continuation": 10, "review": 15, "new_ask": 350}


def percentiles(values):
    ordered = sorted(values)
    return {
        f"p{p}": round(ordered[math.ceil(p * len(ordered) / 100) - 1] / 1e6, 3)
        if ordered
        else None
        for p in (50, 95, 99)
    }


def rows(directory, phase):
    with gzip.open(directory / f"phase-{phase}.csv.gz", "rt", newline="") as f:
        return list(csv.DictReader(f))


def pair(left, right, decisions):
    strata = defaultdict(list)
    verified = Counter()
    other = {row["tick"]: row for row in left}
    if len(other) != len(left) or len({row["tick"] for row in right}) != len(right):
        raise ValueError("duplicate schedule slot")
    for row in right:
        baseline = other.pop(row["tick"])
        point, size = row["point"], row["bytes"]
        if (point, size, row["step"]) != (
            baseline["point"],
            baseline["bytes"],
            baseline["step"],
        ):
            raise ValueError("different class, size or step in paired slot")
        decision = decisions.get(row["decision"])
        if (
            decision
            and decision["point"] == point
            and (
                point != "new_ask"
                or (decision.get("classifier") or {}).get("outcome") == "ok"
            )
        ):
            verified[point] += 1
        if row["status"] == baseline["status"] == "200":
            strata[point, size].append(
                int(row["elapsed_ns"]) - int(baseline["elapsed_ns"])
            )
    if other:
        raise ValueError("unpaired baseline slots")
    result = {}
    for point, limit in POINT_LIMITS.items():
        values = [v for (p, _), data in strata.items() if p == point for v in data]
        required = sum(row["point"] == point for row in right)
        summary = percentiles(values)
        result[point] = {
            "matched": len(values),
            "scheduled": required,
            "added_ms": summary,
            "under_limit": bool(values)
            and len(values) == verified[point] == required
            and sorted(values)[math.ceil(95 * len(values) / 100) - 1] < limit * 1e6,
            "by_bytes": {
                size: {"n": len(data), **percentiles(data)}
                for (p, size), data in sorted(strata.items())
                if p == point
            },
        }
    return result


def read_observations(directory):
    decisions, outcomes = {}, {}
    for path in sorted(directory.glob("records-*.jsonl.gz")):
        with gzip.open(path, "rt") as f:
            for line in f:
                row = json.loads(line)
                key = row["decision_id"]
                if row["type"] == "decision":
                    if key in decisions:
                        raise ValueError("duplicate decision")
                    decisions[key] = row
                elif row["type"] == "outcome" and row["kind"] == "success":
                    outcomes[key] = row
    stamps = defaultdict(dict)
    for path in sorted(directory.glob("timing-*.tsv")):
        with path.open() as f:
            for line in f:
                kind, attempt, ns = line.strip().split("\t")
                stamps[attempt][kind] = int(ns)
    return decisions, outcomes, stamps


def diagnose(directory, phase, samples, next_rows, last_phase, timing, observations):
    def load_snapshot(i):
        return json.loads((directory / f"diagnostics-{i}.json").read_text())

    def counters(i):
        result = Counter()
        for snapshot in load_snapshot(i):
            result.update(snapshot["counters"])
        return result

    delta = counters(phase)
    delta.subtract(counters(phase - 1))
    decisions, outcomes, stamps = observations
    checked = Counter()
    bad_points = Counter()
    classifier = Counter()
    for row in samples:
        decision = decisions.get(row["decision"])
        if decision is None:
            continue
        checked[row["point"]] += 1
        if row["point"] != decision["point"]:
            bad_points[(row["point"], decision["point"])] += 1
        call = decision.get("classifier") or {}
        if call:
            classifier[f"{row['point']}:{call.get('outcome')}"] += 1
    result = {
        "counters": dict(delta),
        "timeout_pct": delta["route_timeout"] * 100 / len(samples),
        "decision_points_checked": dict(checked),
        "decision_point_mismatches": {
            f"{a}->{b}": n for (a, b), n in bad_points.items()
        },
        "classifier_records": dict(classifier),
    }
    if not timing:
        return result

    waits = {
        attempt: ns
        for snapshot in load_snapshot(last_phase)
        for worker in snapshot.get("workers", [snapshot])
        for attempt, ns in worker["waits"]
    }
    pairs = []
    queue, arrival, settlement = [], [], []
    out_of_order = 0
    previous = {}
    measured_ticks = {row["tick"] for row in samples}
    for row in sorted(samples + next_rows, key=lambda row: int(row["tick"])):
        scope = row["session"]
        prior = previous.get(scope)
        previous[scope] = row
        if prior is None or int(prior["step"]) + 1 != int(row["step"]):
            continue
        if prior["tick"] in measured_ticks:
            pairs.append((prior, row))
    for prior, next_row in pairs:
        current = outcomes.get(prior["decision"])
        following = decisions.get(next_row["decision"])
        if current is None or following is None:
            continue
        attempt = current["attempt_id"]
        prior_at = stamps[attempt].get("route_arrival")
        next_at = stamps[following["attempt_id"]].get("route_arrival")
        outcome_at = stamps[attempt].get("outcome_arrival")
        settled_at = stamps[attempt].get("settle_return")
        if prior_at is None or next_at is None or outcome_at is None:
            continue
        if next_at < prior_at:
            out_of_order += 1
            continue
        arrival.append(outcome_at - next_at)
        if attempt in waits:
            queue.append(waits[attempt])
        if settled_at is not None:
            settlement.append(settled_at - next_at)
    return result | {
        "candidate_pairs": len(pairs),
        "out_of_order_route_pairs": out_of_order,
        "queue_wait_ms": {"n": len(queue), **percentiles(queue)},
        "outcome_minus_next_route_ms": {
            "n": len(arrival),
            "route_first": sum(x > 0 for x in arrival),
            **percentiles(arrival),
        },
        "settle_minus_next_route_ms": {
            "n": len(settlement),
            "route_first": sum(x > 0 for x in settlement),
            **percentiles(settlement),
        },
    }


def compare(left, right, phases, diagnostics=True, timing=False):
    results = []
    observations = read_observations(right)
    for phase in phases:
        base, adapted = rows(left, phase), rows(right, phase)
        result = {
            "phase": phase,
            "base_status": Counter(row["status"] for row in base),
            "adapter_status": Counter(row["status"] for row in adapted),
            "base_late_ms": percentiles(int(row["late_ns"]) for row in base),
            "adapter_late_ms": percentiles(int(row["late_ns"]) for row in adapted),
            "base_elapsed_ms": percentiles(int(row["elapsed_ns"]) for row in base),
            "adapter_elapsed_ms": percentiles(
                int(row["elapsed_ns"]) for row in adapted
            ),
            "by_point": pair(base, adapted, observations[0]),
        }
        if diagnostics:
            following = rows(right, phase + 1) if timing and phase < phases[-1] else []
            result.update(
                diagnose(
                    right, phase, adapted, following, phases[-1], timing, observations
                )
            )
        results.append(result)
    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--smoke", action="store_true")
    args = parser.parse_args()
    root = args.directory
    if args.smoke:
        results = {
            "smoke-observed minus smoke-baseline": compare(
                root / "smoke-baseline", root / "smoke-observed", [1], timing=True
            ),
            "smoke-observed minus smoke-unobserved": compare(
                root / "smoke-unobserved",
                root / "smoke-observed",
                [1],
                diagnostics=False,
            ),
        }
    else:
        results = {
            f"run{i}-adapter minus run{i}-baseline": compare(
                root / f"run{i}-baseline", root / f"run{i}-adapter", [1, 2]
            )
            for i in (1, 2)
        }
        timing_arm = root / "timing-adapter"
        observations = read_observations(timing_arm)
        results["timing-adapter (not a gate arm)"] = [
            {
                "phase": phase,
                **diagnose(
                    timing_arm,
                    phase,
                    rows(timing_arm, phase),
                    rows(timing_arm, 2) if phase == 1 else [],
                    2,
                    True,
                    observations,
                ),
            }
            for phase in (1, 2)
        ]
    evidence = {
        str(path.relative_to(root)): sha256(path.read_bytes()).hexdigest()
        for path in sorted(root.rglob("*"))
        if path.is_file() and path.name != "analysis.json"
    }
    print(json.dumps({"results": results, "sha256": evidence}, indent=2))


if __name__ == "__main__":
    main()
