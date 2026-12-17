import asyncio
import os
from pathlib import Path

import pytest
from diagnose_summary import summarize_workers
from worker_probe import aggregate, collect, worker_socket


def test_worker_socket_requires_full_serving_set(tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    directory = Path("workers")

    async def snapshot(*, drain):
        return {"queue_depth": 0 if drain else 2}

    async def scenario():
        async with worker_socket(snapshot, directory):
            with pytest.raises(ValueError, match="expected 2 serving workers, found 1"):
                await collect(2, drain=False, directory=directory)
            (sample,) = await collect(1, drain=False, directory=directory)
            (drained,) = await collect(1, drain=True, directory=directory)
            assert sample["pid"] == drained["pid"] == os.getpid()
            assert sample["queue_depth"] == 2
            assert drained["queue_depth"] == 0
            assert sample["cpu_s"] <= drained["cpu_s"]
            assert sample["now_mono_ns"] <= drained["now_mono_ns"]
        assert list(directory.iterdir()) == []

    asyncio.run(scenario())


def test_worker_aggregate_sums_counters_instead_of_picking_one_process():
    workers = [
        {
            "now_unix_ns": 1,
            "pid": 101,
            "counters": {"route_timeout": 3},
            "queue_depth": 5,
            "probe_counters": {"started_route": 25},
        },
        {
            "now_unix_ns": 2,
            "pid": 102,
            "counters": {"route_timeout": 2, "queue_dropped": 7},
            "queue_depth": 1,
            "queue_in_flight": 4,
            "probe_counters": {"started_route": 50},
        },
        {"now_unix_ns": 0, "pid": 103},
    ]
    sample = aggregate(workers)
    assert sample["counters"] == {"route_timeout": 5, "queue_dropped": 7}
    assert sample["probe_counters"] == {"started_route": 75}
    assert sample["queue_depth"] == 6
    assert sample["queue_in_flight"] == 4
    assert sample["now_unix_ns"] == 2
    assert sample["workers"] == workers


def test_worker_summary_checks_membership_and_excludes_after_drain_cpu():
    def stage(pid, wall, cpu, timeouts):
        worker = {
            "pid": pid,
            "now_unix_ns": wall,
            "now_mono_ns": wall,
            "cpu_s": cpu,
            "counters": {"route_timeout": timeouts},
        }
        return {"sidecars": {"adapter": [aggregate([worker])]}}

    first = stage(1, 1, 10.0, 4)
    window = {
        "before": first,
        "mid_window": [],
        "window_end": stage(1, 2_000_000_001, 11.0, 5),
        "after_drain": stage(1, 3_000_000_001, 12.0, 6),
    }
    summary = summarize_workers(window, expected=1)
    assert summary["serving_cpu_cores"] == 0.5
    assert summary["replicas"][0]["counter_delta"]["route_timeout"] == 2
    window["mid_window"] = [stage(2, 1_000_000_001, 0.0, 0)]
    with pytest.raises(ValueError, match="serving worker set changed"):
        summarize_workers(window, expected=1)
