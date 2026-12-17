"""Compare the two-worker provider path by matched fixture slot."""

import argparse
import json
import math
from bisect import bisect_left
from collections import Counter, defaultdict
from pathlib import Path

from analyze import rows
from tail_summary import by_stage, indexes, stats

SHAPE_FIELDS = (
    "leg",
    "model",
    "body_bytes",
    "effort",
    "reasoning_effort",
    "thinking",
    "delay_ms",
)


def fixture_index(arm):
    payload = json.loads((arm / "provider-traces.json").read_text())
    entries = defaultdict(list)
    for row in payload["traces"]:
        entries[row["slot"]].append(row)
    return entries, payload["drops"]


def wall_path(trace, fixture):
    spans = by_stage(trace)
    labels = ("pre_call_hook", "provider_dispatch", "post_call_success_hook")
    if trace["unfinished"] or any(len(spans[name]) != 1 for name in labels):
        return None, "callback_or_dispatch_span_missing"
    if len(trace["provider_tasks"]) != 1 or len(trace["provider_calls"]) != 1:
        return None, "provider_task_or_send_not_unique"
    if "respond_ns" not in fixture or fixture.get("status") != 200:
        return None, "incomplete_provider_response"
    ((_, pre_end, _),) = spans["pre_call_hook"]
    ((dispatch_begin, dispatch_end, _),) = spans["provider_dispatch"]
    ((success_begin, _, _),) = spans["post_call_success_hook"]
    (task,) = trace["provider_tasks"]
    (call,) = trace["provider_calls"]
    # This provider path does not expose httpcore events. Use the send boundary.
    exited = call.get("send_exit_ns")
    if exited is None or call.get("status") != 200:
        return None, "successful_send_span_missing"
    wall = trace["wall_ns"]
    task_begin, task_end = wall + task["start_ns"], wall + task["ready_ns"]
    send_begin, send_end = wall + call["start_ns"], wall + exited
    if not (
        pre_end
        <= dispatch_begin
        <= dispatch_end
        <= task_begin
        <= send_begin
        <= send_end
        <= task_end
        <= success_begin
    ):
        return None, "span_order_mismatch"
    transport = send_end - send_begin
    fixture_work = fixture["respond_ns"]
    return {
        "pre_call_to_success_hook": success_begin - pre_end,
        "pre_call_to_router_dispatch": dispatch_begin - pre_end,
        "router_dispatch": dispatch_end - dispatch_begin,
        "dispatch_return_to_task_start": task_begin - dispatch_end,
        "task_start_to_httpx_send": send_begin - task_begin,
        "transport_outside_fixture_receive_to_respond": transport - fixture_work,
        "fixture_receive_to_respond": fixture_work,
        "httpx_send_exit_to_task_ready": task_end - send_end,
        "task_ready_to_success_hook": success_begin - task_end,
        "detail_httpx_send_to_send_end": transport,
    }, None


def preparation(trace):
    call = trace["provider_calls"][0]
    prep = call.get("preparation")
    if prep is None:
        return None
    elapsed = call["start_ns"] - prep["start_ns"]
    observed = {}
    for stage, key in (
        ("provider_transform", "transform_cpu"),
        ("provider_json", "encoding_cpu"),
    ):
        matches = [
            cpu
            for name, start, end, cpu in trace["spans"]
            if name == stage and prep["start_ns"] <= start <= end <= call["start_ns"]
        ]
        if len(matches) != 1:
            return None
        observed[key] = matches[0]
    cpu, suspended = prep["cpu_ns"], prep["suspended_ns"]
    return {
        "wall": elapsed,
        "transform_cpu": observed["transform_cpu"],
        "encoding_cpu": observed["encoding_cpu"],
        "other_cpu": cpu - sum(observed.values()),
        "suspended_wall": suspended,
        "running_wall_minus_cpu": elapsed - suspended - cpu,
    }


def compare_shape(before, after, left_task, right_task, mismatches, unknown):
    left, right = dict(before), dict(after)
    left["deployment"] = left_task.get("deployment")
    right["deployment"] = right_task.get("deployment")
    for field in (*SHAPE_FIELDS, "deployment"):
        a, b = left[field], right[field]
        if (
            a == "other"
            or b == "other"
            or (field == "deployment" and (a is None or b is None))
        ):
            unknown[field] += 1
        else:
            mismatches[field] += a != b


def load_loop_lag(arm, traces):
    workers = [
        w
        for r in json.loads((arm / "diagnostics-1.json").read_text())
        for w in r["workers"]
    ]
    probes = [w.get("provider_loop") for w in workers]
    if not all(probes):
        return {}, None
    begin = min(trace["wall_ns"] for trace in traces.values())
    end = max(trace["wall_ns"] for trace in traces.values())
    by_slot, per_worker = {}, []
    for worker, probe in zip(workers, probes, strict=True):
        wakeups = probe["lag"]
        wake_times = [wake for wake, _, _ in wakeups]
        for trace in worker["tail"]["requests"]:
            by_slot[trace["slot"]] = (wake_times, wakeups)
        window = [
            (delay, missed) for wake, delay, missed in wakeups if begin <= wake <= end
        ]
        if window:
            per_worker.append(
                {
                    "wakeup_delay_ms": stats([delay for delay, _ in window]),
                    "missed_ticks": sum(missed for _, missed in window),
                    "drops": probe["lag_drops"],
                }
            )
    return by_slot, per_worker


def max_lag_overlap(begin, end, wake_times, wakeups):
    # A sample estimates the interval from its deadline to its actual wakeup.
    overlaps = []
    for i in range(bisect_left(wake_times, begin), len(wakeups)):
        wake, delay, _ = wakeups[i]
        deadline = wake - delay
        if deadline >= end:
            break
        overlaps.append(min(end, wake) - max(begin, deadline))
    return max(overlaps, default=0)


def stage_lag(trace, wakeups):
    wall = trace["wall_ns"]
    task = wall + trace["provider_tasks"][0]["start_ns"]
    call = trace["provider_calls"][0]
    send, exit_ = wall + call["start_ns"], wall + call["send_exit_ns"]
    return {
        "detail_task_start_to_send_max_loop_lag_overlap": max_lag_overlap(
            task, send, *wakeups
        ),
        "detail_send_to_exit_max_loop_lag_overlap": max_lag_overlap(
            send, exit_, *wakeups
        ),
    }


def summarize(root):
    baseline = root / "diag-provider-shaped-baseline"
    if not baseline.exists():
        baseline = root / "diag-provider-baseline"
    adapter = root / "diag-provider-adapter"
    left, right = (
        {int(row["tick"]): row for row in rows(arm, 1)} for arm in (baseline, adapter)
    )
    if (
        left.keys() != right.keys()
        or len(left) != 12_000
        or any(
            tuple(left[slot][field] for field in ("point", "step", "bytes"))
            != tuple(right[slot][field] for field in ("point", "step", "bytes"))
            for slot in left
        )
    ):
        raise ValueError("expected matching 12,000-slot schedules")
    (base_asgi, _, base_drops), (adapter_asgi, _, adapter_drops) = (
        indexes(arm) for arm in (baseline, adapter)
    )
    (base_fixture, base_fixture_drops), (adapter_fixture, adapter_fixture_drops) = (
        fixture_index(arm) for arm in (baseline, adapter)
    )
    (base_lag, base_lag_stats), (adapter_lag, adapter_lag_stats) = (
        load_loop_lag(arm, traces)
        for arm, traces in ((baseline, base_asgi), (adapter, adapter_asgi))
    )
    skipped = Counter()
    unknown, mismatched = Counter(), Counter()
    body_deltas = Counter()
    shape_n = 0
    counts = {}
    shape_sets = {
        arm: dict(
            Counter(
                json.dumps(
                    {key: row[key] for key in SHAPE_FIELDS if key != "body_bytes"},
                    sort_keys=True,
                )
                for values in index.values()
                for row in values
            )
        )
        for arm, index in (("baseline", base_fixture), ("adapter", adapter_fixture))
    }
    paths = {}
    for slot in left:
        if len(base_fixture[slot]) != 1 or len(adapter_fixture[slot]) != 1:
            skipped["fixture_slot_missing_or_ambiguous"] += 1
            continue
        (a,) = base_fixture[slot]
        (b,) = adapter_fixture[slot]
        if a.get("status") != 200 or b.get("status") != 200:
            skipped["fixture_non_200"] += 1
            continue
        at, bt = base_asgi.get(slot), adapter_asgi.get(slot)
        if at is None or bt is None:
            skipped["proxy_slot_missing"] += 1
            continue
        left_task = at["provider_tasks"][0] if len(at["provider_tasks"]) == 1 else {}
        right_task = bt["provider_tasks"][0] if len(bt["provider_tasks"]) == 1 else {}
        shape_n += 1
        compare_shape(a, b, left_task, right_task, mismatched, unknown)
        body_deltas[b["body_bytes"] - a["body_bytes"]] += 1
        counts[(left_task.get("deployment"), right_task.get("deployment"))] = (
            counts.get((left_task.get("deployment"), right_task.get("deployment")), 0)
            + 1
        )
        wa, error_a = wall_path(at, a)
        wb, error_b = wall_path(bt, b)
        if (
            wa is not None
            and wb is not None
            and slot in base_lag
            and slot in adapter_lag
        ):
            wa.update(stage_lag(at, base_lag[slot]))
            wb.update(stage_lag(bt, adapter_lag[slot]))
        paths[slot] = (wa, wb, error_b or error_a)
    groups = {}
    for point in ("continuation", "review"):
        paired = {
            slot: int(right[slot]["elapsed_ns"]) - int(row["elapsed_ns"])
            for slot, row in left.items()
            if row["point"] == point and row["status"] == right[slot]["status"] == "200"
        }
        p90 = (
            sorted(paired.values())[math.ceil(0.9 * len(paired)) - 1]
            if paired
            else None
        )
        selected = [
            slot for slot, added in paired.items() if p90 is not None and added > p90
        ]
        differences, base_wall, adapter_wall = (defaultdict(list) for _ in range(3))
        exclusions = Counter()
        prep_differences = defaultdict(list)
        for slot in selected:
            wa, wb, reason = paths.get(slot, (None, None, "missing_slot_join"))
            if wa is None or wb is None:
                exclusions[reason] += 1
                continue
            for stage in wa:
                differences[stage].append(wb[stage] - wa[stage])
                base_wall[stage].append(wa[stage])
                adapter_wall[stage].append(wb[stage])
            prep_a = preparation(base_asgi[slot])
            prep_b = preparation(adapter_asgi[slot])
            if prep_a is not None and prep_b is not None:
                for stage, value in prep_a.items():
                    prep_differences[stage].append(prep_b[stage] - value)
        groups[point] = {
            "preparation_delta_ms": {
                stage: stats(values) for stage, values in prep_differences.items()
            },
            "client_paired_added_ms": stats(list(paired.values())) if paired else None,
            "paired_p90_ms": p90 / 1e6 if p90 is not None else None,
            "tail_slots": len(selected),
            "excluded_tail_slots": dict(exclusions),
            **{
                label: {stage: stats(values) for stage, values in columns.items()}
                for label, columns in (
                    ("delta_ms", differences),
                    ("baseline_ms", base_wall),
                    ("adapter_ms", adapter_wall),
                )
            },
        }
    return {
        "manifest": json.loads((root / "manifest.json").read_text()),
        "provider_trace_drops": [base_fixture_drops, adapter_fixture_drops],
        "proxy_trace_drops": [base_drops, adapter_drops],
        "proxy_loop_lag": [base_lag_stats, adapter_lag_stats],
        "http_status": [
            dict(Counter(row["status"] for row in part.values()))
            for part in (left, right)
        ],
        "shape_comparison": {
            "compared": shape_n,
            "skipped": dict(skipped),
            "unknown": dict(unknown),
            "mismatches": dict(mismatched),
            "body_size_delta_counts": dict(sorted(body_deltas.items())),
            "recorded_shapes": shape_sets,
            "deployment_pairs": [[*key, value] for key, value in counts.items()],
        },
        "tail": groups,
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path)
    print(json.dumps(summarize(parser.parse_args().root), indent=2))
