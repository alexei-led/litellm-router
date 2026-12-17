import json
import unittest

from forecast import evaluate, join


def lines(*rows):
    return [json.dumps(row).encode() for row in rows]


class ForecastTests(unittest.TestCase):
    def test_scores_before_learning_and_uses_lower_median(self):
        result = evaluate(
            [("verify", 2), ("verify", 20), ("verify", 2), ("report", 2), (None, 2)]
        )
        self.assertEqual(
            result,
            dict(asks=5, classified=4, learned=2, fixed=27, previous=45, median=27),
        )

    def test_evicts_oldest(self):
        before = [("produce", n) for n in (1, 1, 1, 40, 40, 40)]
        after = evaluate([*before, ("produce", 40)])
        self.assertEqual(after["median"], evaluate(before)["median"])

    def test_join_uses_first_rating_and_checks_scope(self):
        req = dict(main=True, arm="a", turn=1, seq=1, proxy={"decision_id": "1"})
        rows = lines(req, dict(req, seq=2, proxy={"decision_id": "2"}))
        ask = dict(
            type="decision",
            tenant="t",
            decision_id="1",
            point="new_ask",
            scope_hash="s",
            engine="auto",
            rollout="live",
            rating={"phase": {"choice": "produce", "p": 0.59}},
        )
        review = dict(
            ask,
            decision_id="2",
            point="review",
            rating={"phase": {"choice": "verify", "p": 1}},
        )
        self.assertEqual(list(join(rows, lines(ask, review), "t")), [(None, 2)])
        ask = dict(ask, rating={"phase": {"choice": "produce", "p": 0.6}})
        self.assertEqual(list(join(rows, lines(ask, review), "t")), [("produce", 2)])
        for bad in (
            lines(dict(ask, scope_hash="0" * 64), dict(review, scope_hash="0" * 64)),
            lines(ask),
            lines(ask, ask, review),
            lines(ask, dict(review, scope_hash="other")),
            lines(ask, dict(review, tenant="other")),
        ):
            with self.assertRaises((KeyError, ValueError)):
                list(join(rows, bad, "t"))
