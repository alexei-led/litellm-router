"""Explain the continuation and review tails of the matched two-worker pair."""

import argparse
import json
import math
import re
import subprocess
from collections import Counter, defaultdict
from itertools import pairwise
from pathlib import Path
from statistics import mean

from analyze import percentiles, rows
from diagnose_summary import summarize_workers

CALLBACKS = (
    "pre_call_hook",
    "post_call_success_hook",
    "post_call_response_headers_hook",
)
DETAILS = (
    "projection",
    "load_team",
    "deepcopy",
    "serialize",
    "signed_headers",
    "key_read",
    "hmac",
    "pool_assign",
    "write_headers",
    "write_body",
    "validate_reply",
    "guard",
    "apply",
    "httpx_transport",
)


def stats(values):
    return {
        "n": len(values),
        "mean_ms": round(mean(values) / 1e6, 3),
        **percentiles(values),
    }


def indexes(arm):
    requests, transport = {}, {}
    drops = Counter()
    for replica in json.loads((arm / "diagnostics-1.json").read_text()):
        for worker in replica["workers"]:
            drops["request"] += worker["tail"]["trace_drops"]
            for row in worker["tail"]["requests"]:
                slot = row["slot"]
                if slot in requests:
                    raise ValueError("duplicate traced slot")
                requests[slot] = row
            if preflow := worker.get("preflow"):
                drops["transport"] += preflow["call_drops"]
                for call in preflow["calls"]:
                    if call["endpoint"] != "route":
                        continue
                    if call["attempt"] in transport:
                        raise ValueError("duplicate route transport trace")
                    transport[call["attempt"]] = call
    return requests, transport, dict(drops)


def go_index(arm):
    attempts = defaultdict(lambda: defaultdict(list))
    for path in sorted(arm.glob("tail-[12].tsv")):
        with path.open() as stream:
            for line in stream:
                name, attempt, start, elapsed = line.rstrip("\n").split("\t")
                start, elapsed = int(start), int(elapsed)
                attempts[attempt][name].append((start, start + elapsed))
    return attempts


def union_duration(ranges, low, high):
    cursor, total = low, 0
    for start, end in sorted(ranges):
        start, end = max(cursor, start), min(high, end)
        if start < end:
            total += end - start
            cursor = end
    return total


def by_stage(row):
    result = defaultdict(list)
    for name, start, end, cpu in row["spans"]:
        result[name].append((row["wall_ns"] + start, row["wall_ns"] + end, cpu))
    return result


def cost(spans, names, cpu=False):
    return sum(c if cpu else b - a for name in names for a, b, c in spans[name])


def proxy_gaps(spans):
    start, end, _ = spans["proxy"][0]
    callbacks = sorted((a, b, name) for name in CALLBACKS for a, b, _ in spans[name])
    boundaries = [(start, start, "asgi_entry"), *callbacks, (end, end, "asgi_exit")]
    return {
        f"{previous}_to_{following}": start - end
        for (_, end, previous), (start, _, following) in pairwise(boundaries)
    }


def partition(added, base_row, adapted_row, transport, go):
    base, adapted = by_stage(base_row), by_stage(adapted_row)
    if base_row["unfinished"] or adapted_row["unfinished"]:
        return None, "unfinished_python_span"
    if (
        not base["proxy"]
        or not adapted["proxy"]
        or not adapted["adapter_hook"]
        or not adapted["route"]
    ):
        return None, "missing_python_span"
    if not transport or transport["transport_ns"] is None:
        return None, "missing_transport"
    if not go or len(go["handler"]) != 1 or len(go["flow"]) != 1:
        return None, "missing_or_ambiguous_go_handler"
    ((go_start, go_end),) = go["handler"]
    ((flow_start, flow_end),) = go["flow"]
    go_redis = [
        span
        for stage, spans in go.items()
        if stage.startswith("redis/")
        for span in spans
    ]
    redis_wall = union_duration(go_redis, go_start, go_end)
    transport_start = transport["wall_ns"] + transport["transport_ns"]
    headers = [
        end
        for name, _, end, state in transport["io"]
        if name == "receive_headers" and state == "complete"
    ]
    if len(headers) != 1:
        return None, "missing_response_headers"
    header_done = transport["wall_ns"] + headers[0]
    hook_start, hook_end, hook_cpu = adapted["adapter_hook"][0]
    _, route_end, route_cpu = adapted["route"][0]
    if not (
        hook_start <= transport_start <= go_start <= flow_start <= flow_end <= go_end
        and header_done <= route_end <= hook_end
    ):
        return None, "out_of_order_clock_or_span"

    bp, ap = cost(base, ("proxy",)), cost(adapted, ("proxy",))
    bc, ac = cost(base, CALLBACKS), cost(adapted, CALLBACKS)
    apply = cost(adapted, ("apply",))
    wall = {
        "adapter_pre_transport": transport_start - hook_start,
        "transport_to_go_start": go_start - transport_start,
        "go_handler_outside_observed_redis": go_end - go_start - redis_wall,
        "go_handler_with_redis_in_flight": redis_wall,
        "go_end_to_response_headers_signed": header_done - go_end,
        "response_headers_to_route_return": route_end - header_done,
        "adapter_apply": apply,
        "adapter_reply_other": hook_end - route_end - apply,
        "litellm_callbacks_delta_excluding_adapter_hook": ac
        - bc
        - (hook_end - hook_start),
        "other_proxy_delta": ap - ac - (bp - bc),
        "outside_proxy_delta": added - (ap - bp),
    }
    base_gaps, adapted_gaps = proxy_gaps(base), proxy_gaps(adapted)
    for name in base_gaps.keys() & adapted_gaps.keys():
        wall[f"detail_{name}_delta"] = adapted_gaps[name] - base_gaps[name]
    for group in ("pooled", "write_headers", "write_body", "connect"):
        if group == "pooled":
            attempts = transport["pool"]
            if attempts and "wait_exit_ns" in attempts[0]:
                wall["detail_first_pool_call"] = (
                    attempts[0]["wait_exit_ns"] - attempts[0]["queued_ns"]
                )
        else:
            spans = [
                b - a
                for name, a, b, state in transport["io"]
                if name == group and state == "complete"
            ]
            if spans:
                wall[f"detail_{group}"] = sum(spans)
    wall["detail_go_handler"] = go_end - go_start
    wall["detail_go_flow"] = flow_end - flow_start
    redis_calls = {}
    for stage, intervals in go.items():
        if stage.startswith("redis/"):
            durations = [
                min(b, go_end) - max(a, go_start)
                for a, b in intervals
                if a < go_end and b > go_start
            ]
            if durations:
                redis_calls[stage] = len(durations)
                wall[f"detail_{stage}_sum_in_handler"] = sum(durations)
    wall["detail_redis_calls_sum_in_handler"] = sum(
        max(0, min(b, go_end) - max(a, go_start)) for a, b in go_redis
    )
    for name in DETAILS:
        if adapted[name]:
            wall[f"detail_python_{name}"] = cost(adapted, (name,))

    callback_cpu = cost(adapted, CALLBACKS, cpu=True) - cost(base, CALLBACKS, cpu=True)
    proxy_cpu = cost(adapted, ("proxy",), cpu=True) - cost(base, ("proxy",), cpu=True)
    cpu = {
        "proxy_total_delta": proxy_cpu,
        "litellm_callbacks_delta_excluding_adapter_hook": callback_cpu - hook_cpu,
        "other_proxy_delta": proxy_cpu - callback_cpu,
        "adapter_hook": hook_cpu,
        "adapter_route_inclusive": route_cpu,
    }
    marks = adapted_row["cpu_marks"]
    if "pre_transport" in marks:
        cpu["adapter_pre_transport"] = marks["pre_transport"]
    if "route_through_headers" in marks:
        cpu["response_headers_to_route_return"] = (
            route_cpu - marks["route_through_headers"]
        )
    for name in DETAILS:
        if adapted[name]:
            cpu[name] = cost(adapted, (name,), cpu=True)
    pre_copy = [
        span
        for span in adapted["deepcopy"]
        if hook_start <= span[0] <= span[1] <= transport_start
    ]
    wall["detail_pre_transport_deepcopy"] = sum(
        end - start for start, end, _ in pre_copy
    )
    cpu["pre_transport_deepcopy"] = sum(c for _, _, c in pre_copy)
    return {"wall": wall, "cpu": cpu, "redis_calls": redis_calls}, None


def sampled_go_cpu(arm, offered_rate):
    result = Counter()
    profiles = sorted(arm.glob("router-*.tail.cpu.pprof"))
    if len(profiles) != 2:
        return None
    for profile in profiles:
        text = subprocess.run(
            ["go", "tool", "pprof", "-raw", str(profile)],
            check=True,
            capture_output=True,
            text=True,
        ).stdout
        sample = None
        stage = "unlabelled"
        rows = text.split("Samples:\n", 1)[1].split("Locations\n", 1)[0].splitlines()
        if "samples/count cpu/nanoseconds" not in rows[0]:
            raise ValueError("unexpected pprof CPU sample layout")
        for line in rows[1:]:
            if match := re.match(r"\s*\d+\s+(\d+):", line):
                if sample is not None:
                    result[stage] += sample
                sample, stage = int(match[1]), "unlabelled"
            elif match := re.search(r"r1_stage:\[(\w+)\]", line):
                stage = match[1]
        if sample is not None:
            result[stage] += sample
    seconds = json.loads((arm / "tail-profile-window.json").read_text())[
        "requested_seconds"
    ]
    return {
        name: ns / (offered_rate * seconds * 1e6) for name, ns in sorted(result.items())
    }


def summarize(root):
    baseline, adapter = root / "diag-tail-baseline", root / "diag-tail-adapter"
    first = {int(row["tick"]): row for row in rows(baseline, 1)}
    second = {int(row["tick"]): row for row in rows(adapter, 1)}
    if first.keys() != second.keys() or any(
        tuple(row[k] for k in ("point", "step", "bytes"))
        != tuple(second[slot][k] for k in ("point", "step", "bytes"))
        for slot, row in first.items()
    ):
        raise ValueError("unmatched offered schedule")
    base_traces, _, base_drops = indexes(baseline)
    adapter_traces, transport, adapter_drops = indexes(adapter)
    go = go_index(adapter)
    result = {
        "tail": {},
        "trace_drops": {"baseline": base_drops, "adapter": adapter_drops},
    }
    for point in ("continuation", "review"):
        matched = {
            slot: int(right["elapsed_ns"]) - int(first[slot]["elapsed_ns"])
            for slot, right in second.items()
            if right["point"] == point
            and first[slot]["status"] == right["status"] == "200"
        }
        cutoff = sorted(matched.values())[math.ceil(0.9 * len(matched)) - 1]
        aggregates = {dimension: defaultdict(list) for dimension in ("wall", "cpu")}
        selected = excluded = 0
        missing = Counter()
        redis_calls = Counter()
        for slot, added in matched.items():
            if added <= cutoff:
                continue
            selected += 1
            before, after = base_traces.get(slot), adapter_traces.get(slot)
            if before is None or after is None:
                missing["missing_slot"] += 1
                excluded += 1
                continue
            attempt = after["attempt"]
            stages, reason = partition(
                added, before, after, transport.get(attempt), go.get(attempt)
            )
            if stages is None:
                missing[reason] += 1
                excluded += 1
                continue
            aggregates["wall"]["added"].append(added)
            redis_calls.update(stages["redis_calls"])
            for dimension in aggregates:
                for name, ns in stages[dimension].items():
                    aggregates[dimension][name].append(ns)
        result["tail"][point] = {
            "paired_added_ms_all_http_200": stats(list(matched.values())),
            "paired_p90_ms": cutoff / 1e6,
            "selected": selected,
            "complete": selected - excluded,
            "excluded": dict(missing),
            "redis_calls_in_handler": dict(redis_calls),
            **{
                f"{dimension}_ms": {name: stats(ns) for name, ns in columns.items()}
                for dimension, columns in aggregates.items()
            },
        }
    result["go_profile_cpu_ms_per_offered_request_estimate"] = sampled_go_cpu(
        adapter, 200
    )
    result["worker_cores"] = {
        arm.name: summarize_workers(json.loads((arm / "window-1.json").read_text()), 2)[
            "serving_cpu_cores"
        ]
        for arm in (baseline, adapter)
    }
    result["manifest"] = json.loads((root / "manifest.json").read_text())
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path)
    print(json.dumps(summarize(parser.parse_args().root), indent=2))
