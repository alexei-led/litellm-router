"""Summarize and hash retained local diagnosis evidence."""

import argparse
import gzip
import json
from bisect import bisect_left, bisect_right
from collections import Counter, defaultdict
from hashlib import sha256
from itertools import pairwise
from pathlib import Path

from analyze import pair, percentiles, read_observations, rows

TIMEOUTS = {
    "TimeoutError",
    "ReadTimeout",
    "WriteTimeout",
    "ConnectTimeout",
    "PoolTimeout",
}


def jsonlines(path):
    open_text = gzip.open if path.suffix == ".gz" else Path.open
    with open_text(path, "rt") as stream:
        return [json.loads(line) for line in stream]


def delta(first, last):
    return {
        key: last.get(key, 0) - first.get(key, 0)
        for key in sorted(first.keys() | last.keys())
    }


def fixture_counts(before, after):
    result = {}
    for service in ("ingress", "fake-provider"):
        previous, final = before[service], after[service]
        value = {}
        if "probe_error" in previous or "probe_error" in final:
            value["probe_error"] = (
                previous.get("probe_error"),
                final.get("probe_error"),
            )
        else:
            value = {
                name: final[name] - previous[name]
                for name in ("ListenOverflows", "ListenDrops")
            }
            value["somaxconn"] = final["somaxconn"]
            if "counts" in final:
                value["counts"] = delta(previous["counts"], final["counts"])
                value["accept_backlog"] = final["accept_backlog"]
            if final.get("upstream_pool"):
                value["upstream_pool"] = {}
                for replica, last in final["upstream_pool"].items():
                    first = previous["upstream_pool"][replica]
                    counts = delta(first, last)
                    counts.pop("idle")
                    value["upstream_pool"][replica] = counts | {"idle": last["idle"]}
        result[service] = value
    return result


def summarize_window(arm, phase, window, ingress):
    scheduled = rows(arm, phase)
    if (
        len({row["tick"] for row in scheduled}) != window["scheduled"]
        or len(scheduled) != window["scheduled"]
    ):
        raise ValueError("missing or duplicate client slots")
    errors = jsonlines(arm / f"errors-{phase}.jsonl.gz")
    slots = {event["slot"] for event in errors}
    if (
        len(slots) != len(errors)
        or {int(row["tick"]) for row in scheduled if row["status"] != "200"} != slots
    ):
        raise ValueError("client errors do not match the schedule")
    details = Counter()
    stages = Counter()
    error_hops = Counter()
    for event in errors:
        details[
            (
                str(event["status"]),
                event["emitter"],
                event["body_class"],
                event.get("socket_error") or "-",
            )
        ] += 1
        matched = ingress.get(event["slot"], [])
        error_hops["ingress_event" if matched else "no_ingress_error_event"] += 1
    for row in scheduled:
        for event in ingress.get(int(row["tick"]), []):
            stages[(event["stage"], event["fault"])] += 1
    return {
        **{
            key: window[key]
            for key in (
                "rate",
                "scheduled",
                "started_by_end",
                "completed_by_end",
                "http_200_by_end",
                "completed_after_end",
                "outstanding_at_end",
            )
        },
        "status": dict(Counter(row["status"] for row in scheduled)),
        "late_ms": percentiles(int(row["late_ns"]) for row in scheduled),
        "successful_elapsed_ms": percentiles(
            int(row["elapsed_ns"]) for row in scheduled if row["status"] == "200"
        ),
        "client_errors": [[*key, value] for key, value in sorted(details.items())],
        "error_joins": dict(error_hops),
        "ingress_stages": [[*key, value] for key, value in sorted(stages.items())],
        "fixtures_after_drain": fixture_counts(window["before"], window["after_drain"]),
    }


def metrics(snapshot):
    return {
        key: int(value)
        for line in snapshot.get("metrics", "").splitlines()
        if line and not line.startswith("#")
        for key, value in (line.rsplit(" ", 1),)
        if value.isdecimal()
    }


def redis_stats(snapshot):
    stats = {}
    for line in snapshot.get("redis_commandstats", []):
        if line.startswith("cmdstat_"):
            key, value = line.split(":", 1)
            fields = dict(field.split("=", 1) for field in value.split(","))
            stats[key] = {
                name: int(fields[name])
                for name in ("calls", "usec", "failed_calls")
                if name in fields
            }
    return stats


def summarize_preflow(snapshot, window_start_ns, stamps, window_end_ns=float("inf")):
    """Join retained calls to Go route arrivals; report stages by outcome."""
    calls = [
        c for c in snapshot["calls"] if window_start_ns <= c["wall_ns"] < window_end_ns
    ]
    lag = sorted(
        item for item in snapshot["lag"] if window_start_ns <= item[0] < window_end_ns
    )
    lag_times = [ts for ts, _, _ in lag]
    groups = defaultdict(lambda: defaultdict(list))
    reached = Counter()
    reassignments = defaultdict(list)
    for call in calls:
        outcome = (
            call["endpoint"],
            "timeout" if call["result"] in TIMEOUTS else call["result"],
        )
        stage_ns = groups[outcome]
        elapsed = call["elapsed_ns"]
        start_ns = call["wall_ns"]
        stage_ns["elapsed"].append(elapsed)
        reached[(*outcome, "calls")] += 1
        if call["transport_ns"] is not None:
            stage_ns["start_to_transport"].append(call["transport_ns"])
        if call["key_reads_ns"]:
            stage_ns["read_key"].append(sum(call["key_reads_ns"]))
        if call["transport_ns"] is not None and not call["pool"]:
            reached[(*outcome, "no_pool_telemetry_after_transport")] += 1
        attempts = call["pool"]
        for i, attempt in enumerate(attempts):
            pool = "pool" if i == 0 else "pool_reassign"
            queued = attempt["queued_ns"]
            assigned = attempt.get("assigned_ns")
            resumed = attempt.get("wait_exit_ns")
            waiting = attempt.get("waiting")
            if (
                waiting
                and waiting["connections"] >= waiting["limit"]
                and not waiting["available"]
            ):
                reached[(*outcome, "wait_with_pool_full_at_entry")] += 1
            if waiting:
                reached[(*outcome, "wait_unassigned_at_entry")] += 1
            if state := attempt.get("state_at_clear"):
                reached[(*outcome, f"clear/{state}")] += 1
            if assigned is None:
                reached[(*outcome, f"{pool}_unassigned")] += 1
                stage_ns[f"{pool}_queue_lower_bound"].append(
                    (resumed or elapsed) - queued
                )
                continue
            stage_ns[f"{pool}_enqueue_to_assign"].append(assigned - queued)
            if resumed is not None:
                stage_ns[f"{pool}_assign_to_wait_exit"].append(resumed - assigned)
        seen = {}
        completed = {}
        for name, start, end, state in call["io"]:
            seen.setdefault(name, start)
            if state == "complete" and end is not None:
                stage_ns[name].append(end - start)
                completed[name] = end
            else:
                reached[(*outcome, f"{name}_incomplete")] += 1
                stage_ns[f"{name}_lower_bound"].append(
                    (elapsed if end is None else end) - start
                )
        for name in {"write_headers", "write_body", "receive_headers"} - seen.keys():
            reached[(*outcome, f"{name}_not_observed")] += 1
        write_start = seen.get("write_headers")
        if attempts:
            wrote = "write_started" if write_start is not None else "no_write"
            reassignments[(*outcome, wrote)].append(len(attempts) - 1)
            # A clear follows ConnectionNotAvailable, not a wait for capacity.
            retry_gaps = sum(
                current["queued_ns"] - previous["wait_exit_ns"]
                for previous, current in pairwise(attempts)
            )
            stage_ns[f"retry_gap_sum_{wrote}"].append(retry_gaps)
            if write_start is not None and "wait_exit_ns" in attempts[0]:
                stage_ns["first_pool_wait_exit_to_write_start"].append(
                    write_start - attempts[0]["wait_exit_ns"]
                )
        if "write_body" in completed and "receive_headers" in completed:
            stage_ns["write_complete_to_headers"].append(
                completed["receive_headers"] - completed["write_body"]
            )
        connection = (
            "connect_new"
            if "connect" in seen
            else "reused"
            if "write_headers" in seen
            else "connection_unknown"
        )
        reached[(*outcome, connection)] += 1
        if call["endpoint"] == "route":
            arrival = stamps.get(call["attempt"], {}).get("route_arrival")
            if arrival is None:
                reached[(*outcome, "no_flow_stamp")] += 1
            elif write_start is None:
                reached[(*outcome, "flow_without_write_telemetry")] += 1
            elif arrival < start_ns + write_start:
                reached[(*outcome, "flow_before_write_or_clock_skew")] += 1
            else:
                stage_ns["start_to_flow"].append(arrival - start_ns)
                stage_ns["write_start_to_flow"].append(arrival - start_ns - write_start)
                if arrival > start_ns + elapsed:
                    reached[(*outcome, "flow_after_call_end")] += 1
        lo = bisect_left(lag_times, start_ns)
        hi = bisect_right(lag_times, start_ns + elapsed)
        if hi > lo:
            stage_ns["max_loop_lag_while_outstanding"].append(
                max(d for _, d, _ in lag[lo:hi])
            )
    return {
        "versions": snapshot["versions"],
        "limits": snapshot["limits"],
        "event_limits": snapshot.get("event_limits"),
        "trial": snapshot.get("trial"),
        "loop": snapshot["loop"],
        "cpu_s_process_total": snapshot["cpu_s"],
        "drops": {"calls": snapshot["call_drops"], "lag": snapshot["lag_drops"]},
        "loop_lag_ms": {"n": len(lag), **percentiles(d for _, d, _ in lag)},
        "loop_lag_missed_ticks": sum(missed for _, _, missed in lag),
        "counts": {"/".join(key): value for key, value in sorted(reached.items())},
        "reassignments_per_call": {
            "/".join(key): dict(sorted(Counter(values).items()))
            for key, values in sorted(reassignments.items())
        },
        "stage_ms": {
            "/".join(outcome): {
                name: {"n": len(values), **percentiles(values)}
                for name, values in sorted(stages.items())
            }
            for outcome, stages in sorted(groups.items())
        },
    }


def active_profile(arm):
    raw = arm / "litellm-1.cpu.raw"
    if not raw.is_file():
        return None
    counts = Counter()
    with raw.open() as stream:
        for line in stream:
            stack, weight = line.rsplit(" ", 1)
            label = "adapter_inclusive" if "router_adapter.py:" in stack else "other"
            counts[label] += int(weight)
    total = counts.total()
    window = json.loads((arm / "profile-window.json").read_text())
    return window | {
        "folded_stack_weight": total,
        "adapter_inclusive_weight": counts["adapter_inclusive"],
        "adapter_inclusive_share": counts["adapter_inclusive"] / total
        if total
        else None,
    }


def summarize_adapter(arm, window):
    decisions, _, stamps = read_observations(arm)
    stages = (
        window["before"],
        *window["mid_window"],
        window["window_end"],
        window["after_drain"],
    )
    adapter = [stage["sidecars"].get("adapter") for stage in stages]
    final = json.loads((arm / "diagnostics-1.json").read_text())
    result = []
    for index, snapshot in enumerate(final):
        samples = [stage[index] if stage else None for stage in adapter]
        first = samples[0]
        result.append(
            {
                "replica": index + 1,
                "counter_delta": delta(first["counters"], snapshot["counters"])
                if first
                else None,
                "queue_samples": [
                    None
                    if item is None
                    else {
                        "elapsed_s": (item["now_unix_ns"] - first["now_unix_ns"]) / 1e9
                        if first
                        else None,
                        "depth": item["queue_depth"],
                        "queue_drops": item["counters"].get("queue_dropped", 0)
                        - first["counters"].get("queue_dropped", 0)
                        if first
                        else None,
                        "probe_delta": delta(
                            first["probe_counters"], item["probe_counters"]
                        )
                        if first
                        else None,
                    }
                    for item in samples
                ],
                "call_ms": {},
                "route_timeout_join": {},
            }
        )
        durations = defaultdict(list)
        timeout_arrival = []
        no_arrival = 0
        for endpoint, attempt, start, elapsed, status in snapshot["calls"]:
            if first and start < first["now_unix_ns"]:
                continue
            durations[f"{endpoint}:{status}"].append(elapsed)
            if endpoint == "route" and status in TIMEOUTS:
                stamp = stamps.get(attempt, {}).get("route_arrival")
                if stamp is None:
                    no_arrival += 1
                else:
                    timeout_arrival.append(stamp - start)
        result[-1]["call_ms"] = {
            key: {"n": len(values), **percentiles(values)}
            for key, values in sorted(durations.items())
        }
        result[-1]["route_timeout_join"] = {
            "joined": len(timeout_arrival),
            "no_arrival": no_arrival,
            "client_start_to_flow_ms": percentiles(timeout_arrival),
        }
        waits = [
            ns
            for attempt, ns in snapshot["waits"]
            if first
            and stamps.get(attempt, {}).get("outcome_arrival", -1)
            >= first["now_unix_ns"]
        ]
        if "preflow" in snapshot and first and (last := samples[-2]):
            summary = summarize_preflow(
                snapshot["preflow"], first["now_unix_ns"], stamps, last["now_unix_ns"]
            )
            cpu_delta = last["preflow"]["cpu_s"] - first["preflow"]["cpu_s"]
            wall_s = (last["now_unix_ns"] - first["now_unix_ns"]) / 1e9
            summary["replica_snapshot_window"] = {
                "wall_s": wall_s,
                "cpu_s": cpu_delta,
                "mean_cpu_cores": cpu_delta / wall_s if wall_s > 0 else None,
            }
            result[-1]["preflow"] = summary
        result[-1]["queue_wait_ms"] = {"n": len(waits), **percentiles(waits)}
        name = f"router-{index + 1}"
        before, end = (
            stage["sidecars"].get(name, {}) for stage in (stages[0], stages[-2])
        )
        if "metrics" in before and "metrics" in end:
            result[-1]["sidecar_window"] = delta(metrics(before), metrics(end))
        if "classifier" in before and "classifier" in end:
            result[-1]["classifier_window"] = delta(
                json.loads(before["classifier"]), json.loads(end["classifier"])
            )
    classifier = Counter()
    for decision in decisions.values():
        rating = decision.get("classifier") or {}
        if outcome := rating.get("outcome"):
            classifier[outcome] += 1
    redis_before = redis_stats(stages[0]["sidecars"])
    redis_end = redis_stats(stages[-2]["sidecars"])
    redis = (
        {
            name: delta(redis_before.get(name, {}), row)
            for name, row in sorted(redis_end.items())
        }
        if redis_before and redis_end
        else None
    )
    return {
        "replicas": result,
        "classifier_all_records_including_warmup": dict(classifier),
        "redis_commandstats_window": redis,
    }


def summarize_workers(window, expected):
    """Compare matching serving PIDs, excluding Uvicorn's supervisor."""
    snapshots = [
        stage["sidecars"]["adapter"]
        for stage in (
            window["before"],
            *window["mid_window"],
            window["window_end"],
            window["after_drain"],
        )
    ]
    replicas = []
    for replica, stages in enumerate(zip(*snapshots, strict=True), 1):
        per_pid = [
            {item["pid"]: item for item in sample["workers"]} for sample in stages
        ]
        before, end = per_pid[0], per_pid[-2]
        if len(before) != expected or any(
            sample.keys() != before.keys() for sample in per_pid
        ):
            raise ValueError(
                f"replica {replica} serving worker set changed inside the run"
            )
        cpu = []
        for pid, first in sorted(before.items()):
            last = end[pid]
            wall_s = (last["now_mono_ns"] - first["now_mono_ns"]) / 1e9
            cpu_s = last["cpu_s"] - first["cpu_s"]
            if wall_s <= 0 or cpu_s < 0:
                raise ValueError(
                    f"invalid CPU sample for replica {replica} worker {pid}"
                )
            cpu.append({"wall_s": wall_s, "cpu_s": cpu_s, "cores": cpu_s / wall_s})
        start = stages[0]
        replicas.append(
            {
                "replica": replica,
                "cpu": cpu,
                "counter_delta": delta(start["counters"], stages[-1]["counters"]),
                "queue_samples": [
                    {
                        "elapsed_s": (sample["now_unix_ns"] - start["now_unix_ns"])
                        / 1e9,
                        "depth": sample["queue_depth"],
                        "in_flight": sample["queue_in_flight"],
                        "probe_delta": delta(
                            start["probe_counters"], sample["probe_counters"]
                        ),
                    }
                    for sample in stages
                ],
            }
        )
    return {
        "workers_per_replica": expected,
        "serving_cpu_cores": sum(
            process["cores"] for replica in replicas for process in replica["cpu"]
        ),
        "replicas": replicas,
    }


def summarize_worker_comparisons(root, arms):
    comparisons = {}
    for count in (2, 4):
        base_name, adapter_name = (
            f"diag-workers-{count}-{label}" for label in ("baseline", "adapter")
        )
        baseline = arms.get(base_name)
        adapter = arms.get(adapter_name)
        if baseline and adapter:
            base_phase, adapter_phase = baseline["phases"][0], adapter["phases"][0]
            if (base_phase["rate"], base_phase["scheduled"]) != (
                adapter_phase["rate"],
                adapter_phase["scheduled"],
            ):
                raise ValueError(
                    "worker CPU comparison requires the same offered workload"
                )
            base_cores = baseline["workers"]["serving_cpu_cores"]
            adapter_cores = adapter["workers"]["serving_cpu_cores"]
            adapter_dir = root / adapter_name
            comparisons[count] = {
                "burst_pair": pair(
                    rows(root / base_name, 1),
                    rows(adapter_dir, 1),
                    read_observations(adapter_dir)[0],
                ),
                "baseline_serving_cores": base_cores,
                "adapter_serving_cores": adapter_cores,
                "added_cpu_ms_per_offered_request": (adapter_cores - base_cores)
                * 1000
                / adapter_phase["rate"],
            }
    return comparisons


def summarize(root):
    result = {"manifest": json.loads((root / "manifest.json").read_text()), "arms": {}}
    for arm in sorted(path for path in root.iterdir() if path.is_dir()):
        ingress = defaultdict(list)
        for event in jsonlines(arm / "ingress-errors.jsonl"):
            ingress[event["slot"]].append(event)
        settings = json.loads((arm / "fixture-settings.json").read_text())
        phases = []
        for path in sorted(arm.glob("window-*.json")):
            window = json.loads(path.read_text())
            phases.append(
                summarize_window(arm, int(path.stem.split("-")[1]), window, ingress)
            )
        details = {"fixture_settings": settings, "phases": phases}
        if arm.name in {"diag-profile", "diag-reuse-adapter"} or arm.name.startswith(
            "diag-preflow"
        ):
            details["adapter"] = summarize_adapter(
                arm, json.loads((arm / "window-1.json").read_text())
            )
            if arm.name.startswith("diag-preflow"):
                details["active_python_profile"] = active_profile(arm)
        if arm.name.startswith("diag-workers-"):
            expected = int(arm.name.split("-")[2])
            details["workers"] = summarize_workers(
                json.loads((arm / "window-1.json").read_text()), expected
            )
        result["arms"][arm.name] = details
    if comparisons := summarize_worker_comparisons(root, result["arms"]):
        result["worker_comparisons"] = comparisons
    result["sha256"] = {
        str(path.relative_to(root)): sha256(path.read_bytes()).hexdigest()
        for path in sorted(root.rglob("*"))
        if path.is_file() and path.name != "summary.json"
    }
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path)
    args = parser.parse_args()
    print(json.dumps(summarize(args.root), indent=2))


if __name__ == "__main__":
    main()
