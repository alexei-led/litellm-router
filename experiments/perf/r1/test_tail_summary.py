from tail_summary import partition, union_duration


def test_redis_interval_union_does_not_double_count_or_include_late_work():
    assert union_duration([(10, 25), (20, 40), (45, 55), (56, 60)], 15, 50) == 30


def test_tail_partition_accounts_for_signed_added_latency_and_nested_cpu():
    base = {
        "wall_ns": 0,
        "unfinished": 0,
        "spans": [("proxy", 0, 100, 50), ("pre_call_hook", 2, 10, 3)],
    }
    adapted = {
        "wall_ns": 0,
        "unfinished": 0,
        "spans": [
            ("proxy", 0, 180, 70),
            ("pre_call_hook", 5, 100, 20),
            ("adapter_hook", 10, 90, 15),
            ("route", 20, 80, 8),
            ("apply", 85, 89, 4),
        ],
        "cpu_marks": {"pre_transport": 4, "route_through_headers": 6},
    }
    transport = {
        "wall_ns": 20,
        "transport_ns": 5,
        "pool": [{"queued_ns": 6, "wait_exit_ns": 8}],
        "io": [("receive_headers", 28, 45, "complete")],
    }
    go = {
        "handler": [(35, 55)],
        "flow": [(40, 50)],
        "redis/evalsha": [(42, 45), (44, 48)],
    }
    values, reason = partition(90, base, adapted, transport, go)
    assert reason is None
    assert (
        sum(
            ns
            for stage, ns in values["wall"].items()
            if not stage.startswith("detail_")
        )
        == 90
    )
    assert values["wall"]["go_handler_with_redis_in_flight"] == 6
    assert values["wall"]["detail_redis_calls_sum_in_handler"] == 7
    assert values["wall"]["outside_proxy_delta"] == 10
    assert values["cpu"]["litellm_callbacks_delta_excluding_adapter_hook"] == 2
    assert values["cpu"]["response_headers_to_route_return"] == 2
