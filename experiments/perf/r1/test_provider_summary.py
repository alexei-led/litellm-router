import pytest
from provider_probe import match_provider_shape
from provider_summary import max_lag_overlap, wall_path


def test_shape_control_changes_effort_and_thinking_without_changing_ingress():
    original = {"model": "router/auto", "output_config": {"effort": "high", "keep": 1}}
    assert match_provider_shape(original) == {
        "model": "router/auto",
        "metadata": {},
        "output_config": {"effort": "low", "keep": 1},
        "thinking": {"type": "adaptive"},
    }
    assert original["output_config"]["effort"] == "high"
    assert "thinking" not in original


@pytest.fixture
def trace():
    return {
        "wall_ns": 1000,
        "unfinished": 0,
        "spans": [
            ("pre_call_hook", 5, 10, 3),
            ("provider_dispatch", 12, 14, 2),
            ("post_call_success_hook", 60, 64, 3),
        ],
        "provider_tasks": [{"start_ns": 16, "ready_ns": 55}],
        "provider_calls": [{"start_ns": 24, "send_exit_ns": 50, "status": 200}],
    }


def test_provider_partition_sums_and_keeps_fixture_time_separate(trace):
    stages, error = wall_path(trace, {"status": 200, "respond_ns": 7})
    assert error is None
    assert stages["task_start_to_httpx_send"] == 8
    assert stages["transport_outside_fixture_receive_to_respond"] == 19
    assert stages["fixture_receive_to_respond"] == 7
    assert (
        sum(
            value
            for stage, value in stages.items()
            if stage != "pre_call_to_success_hook" and not stage.startswith("detail_")
        )
        == stages["pre_call_to_success_hook"]
        == 50
    )


def test_partition_rejects_task_ready_before_send_exit(trace):
    trace["provider_tasks"][0]["ready_ns"] = 49
    assert wall_path(trace, {"status": 200, "respond_ns": 7}) == (
        None,
        "span_order_mismatch",
    )


def test_lag_overlap_counts_only_the_intersection_with_the_stage():
    wakeups = [(15, 4, 0), (31, 10, 0), (60, 0, 0)]
    assert max_lag_overlap(12, 27, [15, 31, 60], wakeups) == 6
    assert max_lag_overlap(16, 21, [15, 31, 60], wakeups) == 0
