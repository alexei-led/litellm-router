import json
import unittest

from replay import replay


def request(seq, model: str | None = "A", effort: str | None = "low", **fields):
    return {
        "seq": seq,
        "arm": "synthetic",
        "turn": 1,
        "main": True,
        "served_model": model,
        "effort": effort,
        "error": None,
        "start_ms": seq * 100,
        "end_ms": seq * 100 + 25,
        "cost": {
            "tokens": {"input": 1, "cache_read": 4, "cache_write": 2, "output": seq},
            "usd_by_class": {
                "input": 1,
                "cache_read": 2,
                "cache_write": 3,
                "output": 4,
            },
            "usd": 10,
        },
        **fields,
    }


def report(*rows):
    return replay(map(json.dumps, rows))


class ReplayTest(unittest.TestCase):
    def test_overlapping_model_returns_with_effort_changes_and_partial_reads(self):
        back = request(4, "A", "high", start_ms=450, end_ms=475)
        back["cost"]["usd_by_class"].update(cache_write=0, output=7)
        back["cost"]["tokens"].update(cache_write=0, cache_read=100)
        result = report(
            request(1),
            request(2, "B", "high", cold_usd=0),
            request(3, "B", "low"),
            back,
            request(5, "B"),
        )
        model = result["model"]
        self.assertEqual((model["requests"], model["returns"]), (3, 2))
        self.assertEqual(result["effort_only"]["requests"], 1)
        self.assertEqual(model["known_input_write_usd"], 9)
        self.assertEqual(model["known_model_usd"], 30)
        self.assertEqual(result["main"]["priced_output_tokens"], 15)
        first, second, last = model["windows"]
        self.assertEqual(first["target_requests"], 2)
        self.assertEqual(first["away_ms"], 325)
        self.assertEqual(first["entry"]["gap_ms"], 75)
        self.assertEqual(first["entry"]["input_write_usd"], 4)
        self.assertEqual(first["return"]["gap_ms"], 125)
        self.assertEqual(first["return"]["tokens"]["cache_read"], 100)
        self.assertEqual(first["return"]["input_write_usd"], 1)
        self.assertEqual(first["return"], second["entry"])
        self.assertEqual(second["return"], last["entry"])
        self.assertNotIn("return", last)

    def test_effort_reversal_requires_same_model_and_known_effort(self):
        result = report(
            request(1),
            request(2, effort="high"),
            request(3),
            request(4, effort=None),
            request(5, effort="high"),
            request(6, "B"),
        )
        self.assertEqual(result["model"]["requests"], 1)
        moves = result["effort_only"]
        self.assertEqual((moves["requests"], moves["returns"]), (2, 1))
        self.assertEqual(moves["windows"][0]["return"]["to_effort"], "low")

    def test_failure_breaks_adjacency_background_is_excluded_and_no_indirect_return(
        self,
    ):
        result = report(
            request(1),
            request(2, "C", main=False),
            request(3, "B"),
            request(4, "C"),
            request(5),
            request(6, None, error="failed", cost=None, end_ms=None),
            request(7, "C"),
        )
        self.assertEqual(result["background_excluded"], 1)
        self.assertEqual(result["failed"], 1)
        self.assertEqual(result["main"]["requests"], 6)
        self.assertEqual(result["main"]["missing_usage"], 1)
        self.assertEqual(result["model"]["requests"], 3)
        self.assertEqual(result["model"]["returns"], 0)

    def test_missing_total_and_missing_components_are_distinct_from_zero(self):
        zero = request(2, "B")
        zero["cost"].update(usd=0, usd_by_class={k: 0 for k in zero["cost"]["tokens"]})
        unknown = request(3, "A")
        unknown["cost"].update(usd=None, usd_by_class={"input": 0})
        moves = report(request(1, end_ms=None), zero, unknown)["model"]
        self.assertEqual(moves["unpriced"], 1)
        self.assertEqual(moves["zero_usd"], 1)
        self.assertEqual(moves["known_model_usd"], 0)
        self.assertEqual(moves["priced_output_tokens"], 2)
        self.assertEqual(moves["known_tokens"]["output"], 5)
        self.assertEqual(moves["missing_input_write_usd"], 1)
        window = moves["windows"][0]
        self.assertIsNone(window["away_ms"])
        self.assertEqual(window["entry"]["input_write_usd"], 0)
        self.assertIsNone(window["return"]["input_write_usd"])
        stay = report(request(1, cost=None), request(2, cost=None))
        self.assertIsNone(stay["main"]["known_model_usd"])
        self.assertEqual(stay["model"]["requests"], 0)

    def test_horizon_is_observed_in_turn_and_never_taken_from_benchmark_labels(self):
        first = request(1, phase="ignored", message_id="ignored")
        self.assertNotIn("remaining_in_turn_by_point", report(first))
        first["proxy"] = {"point": "new_ask", "decision_id": "ignored"}
        result = report(
            first, request(2), request(3, turn=2, proxy={"point": "new_ask"})
        )
        self.assertNotIn("ignored", json.dumps(result))
        self.assertEqual(
            result["remaining_in_turn_by_point"],
            {"proxy.new_ask": {"n": 2, "median": 1.5, "max": 2}},
        )

    def test_bad_records_fail_closed_without_echoing_input(self):
        for bad in [
            "{private",
            b"\xff",
            "[]",
            json.dumps(request(1)),
            json.dumps(request(2, arm="private")),
            json.dumps(request(2, main=1)),
            json.dumps(request(2, cost={"usd": float("nan")})),
            json.dumps(request(2, cost={"usd": -1})),
            json.dumps(request(2, cost=[])),
            json.dumps(request(2, cost={"tokens": {"input": True}})),
            json.dumps(request(2, start_ms=50)),
        ]:
            with self.subTest(bad=bad):
                with self.assertRaisesRegex(ValueError, "^invalid request at line 2$"):
                    replay([json.dumps(request(1)), bad])


if __name__ == "__main__":
    unittest.main()
