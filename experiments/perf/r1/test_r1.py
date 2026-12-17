import json
import sys
from collections import Counter

import pytest
import run
from analyze import diagnose, pair, percentiles
from mix import LANES, P50_BYTES, P99_BYTES, STEPS, Mix


def test_class_size_and_lineage():
    mix = Mix("test")
    prior = {}
    classes, sizes = Counter(), Counter()
    for tick in range(-LANES * STEPS, LANES * STEPS):
        request = mix.at(tick)
        if request is None:
            assert tick < 0
            continue
        messages = json.loads(request.body)["messages"]
        if request.step:
            assert prior[request.session] == messages[:-2]
        prior[request.session] = messages
        if tick >= 0:
            classes[request.point] += 1
            sizes[len(request.body)] += 1
    assert classes == {"new_ask": 300, "continuation": 1600, "review": 100}
    assert sizes == {P50_BYTES: 1960, P99_BYTES: 40}


@pytest.mark.parametrize(("tick", "size"), [(0, P99_BYTES), (20, P50_BYTES)])
def test_gate_shape_preserves_body_buckets_and_uses_e6_controls(tick, size):
    request = Mix("gate", claude_shape=True).at(tick)
    assert request is not None
    assert len(request.body) == size
    body = json.loads(request.body)
    assert body["thinking"] == {"type": "adaptive", "display": "updates"}
    assert body["output_config"] == {"effort": "high"}
    assert body["stream"] is False


def test_nearest_rank_preserves_signed_differences():
    data = [ns * 1_000_000 for ns in range(-9, 11)]
    assert percentiles(data) == {"p50": 0, "p95": 9, "p99": 10}
    assert percentiles([-3_000_000, -2_000_000, -1_000_000]) == {
        "p50": -2,
        "p95": -1,
        "p99": -1,
    }


def ask_row():
    return {
        "tick": "1",
        "point": "new_ask",
        "step": "0",
        "bytes": "8192",
        "status": "200",
        "elapsed_ns": "1",
        "decision": "d1",
    }


def test_errors_do_not_count_as_successful_pairs():
    a = ask_row()
    b = a | {"status": "503"}
    result = pair([a], [b], {})["new_ask"]
    assert result["scheduled"] == 1
    assert result["matched"] == 0
    assert not result["under_limit"]


def test_partial_success_does_not_pass_schedule_gate():
    first = ask_row()
    second = first | {"tick": "2", "decision": "d2"}
    verified = {"point": "new_ask", "classifier": {"outcome": "ok"}}
    decisions = {"d1": verified, "d2": verified}
    baseline = [first, second]
    complete = pair(baseline, baseline, decisions)["new_ask"]
    assert complete["under_limit"]
    partial = pair(
        baseline, [first, second | {"status": "503", "decision": ""}], {"d1": verified}
    )["new_ask"]
    assert partial["scheduled"] == 2
    assert partial["matched"] == 1
    assert not partial["under_limit"]


@pytest.mark.parametrize(
    "decision",
    [
        {},
        {"point": "new_ask"},
        {"point": "new_ask", "classifier": {"outcome": "timeout"}},
        {"point": "continuation", "classifier": {"outcome": "ok"}},
    ],
    ids=["missing", "no-classifier", "timeout", "wrong-point"],
)
def test_latency_gate_requires_a_matching_decision_and_successful_classifier(decision):
    row = ask_row()
    result = pair([row], [row], {"d1": decision})["new_ask"]
    assert result["matched"] == 1
    assert result["added_ms"]["p95"] == 0
    assert not result["under_limit"]


@pytest.mark.parametrize(
    ("added_ns", "under_limit"), [(0, True), (349_000_000, True), (350_000_000, False)]
)
def test_verified_new_ask_requires_latency_strictly_below_limit(added_ns, under_limit):
    row = ask_row()
    adapted = row | {"elapsed_ns": str(int(row["elapsed_ns"]) + added_ns)}
    verified = {"point": "new_ask", "classifier": {"outcome": "ok"}}
    result = pair([row], [adapted], {"d1": verified})["new_ask"]
    assert result["added_ms"]["p95"] == added_ns / 1_000_000
    assert result["under_limit"] is under_limit


@pytest.mark.parametrize(
    "fixture",
    [
        {"waits": [["a0", 500_000], ["a2", 9_000_000]]},
        {"workers": [{"waits": [["a2", 9_000_000]]}, {"waits": [["a0", 500_000]]}]},
    ],
    ids=["single-worker", "multi-worker"],
)
def test_timing_excludes_routes_that_arrived_out_of_order(tmp_path, fixture):
    samples = [
        {
            "session": session,
            "tick": str(tick),
            "step": str(step),
            "point": "continuation",
            "decision": f"d{tick}",
        }
        for tick, (session, step) in enumerate((("a", 0), ("a", 1), ("b", 0), ("b", 1)))
    ]
    decisions = {
        f"d{i}": {"point": "continuation", "attempt_id": f"a{i}"} for i in range(4)
    }
    outcomes = {f"d{i}": {"attempt_id": f"a{i}"} for i in (0, 2)}
    stamps = {
        "a0": {
            "route_arrival": 0,
            "outcome_arrival": 3_000_000,
            "settle_return": 4_000_000,
        },
        "a1": {"route_arrival": 2_000_000},
        "a2": {
            "route_arrival": 2_000_000,
            "outcome_arrival": 20_000_000,
            "settle_return": 30_000_000,
        },
        "a3": {"route_arrival": 1_000_000},
    }
    (tmp_path / "diagnostics-0.json").write_text('[{"counters": {}}]')
    (tmp_path / "diagnostics-1.json").write_text(
        json.dumps([{"counters": {}} | fixture])
    )
    result = diagnose(tmp_path, 1, samples, [], 1, True, (decisions, outcomes, stamps))
    assert result["candidate_pairs"] == 2
    assert result["out_of_order_route_pairs"] == 1
    for metric, p95 in (
        ("queue_wait_ms", 0.5),
        ("outcome_minus_next_route_ms", 1),
        ("settle_minus_next_route_ms", 2),
    ):
        assert result[metric]["n"] == 1
        assert result[metric]["p95"] == p95


def test_only_rejects_names_outside_selected_mode_before_setup(
    tmp_path, monkeypatch, capsys
):
    output = tmp_path / "output"
    args = [
        "run.py",
        str(output),
        "--smoke",
        "--only",
        "smoke-baseline",
        "run2-adapter",
        "bad-arm",
    ]

    def unexpected_setup(*args, **kwargs):
        pytest.fail("setup ran before invalid arms were rejected")

    monkeypatch.setattr(sys, "argv", args)
    monkeypatch.setattr(run, "prepare", unexpected_setup)
    monkeypatch.setattr(run, "cmd", unexpected_setup)
    with pytest.raises(SystemExit) as error:
        run.main()
    assert error.value.code != 0
    assert "unknown --only arms: bad-arm, run2-adapter" in capsys.readouterr().err
    assert not output.exists()
