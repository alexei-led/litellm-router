import io
import unittest
from contextlib import redirect_stdout
from dataclasses import replace

from demo import PREFIX, PRICES, ROUTE, main
from prefix_replay import MAX_GAPS, MAX_PREFIXES, Forecast, Replay


def run(prices=PRICES, *, count=2, spend=200, idle=15):
    return Replay({"toy": prices, "other": prices}, count=count, spend=spend, idle=idle)


def observe(replay, at, reads: int | None = 100, *, route=ROUTE, prefix=PREFIX, ttl=10):
    return replay.observe(at, route, prefix, tokens=100, read_tokens=reads, ttl=ttl)


def warm(replay, *, reads: int | None = 100, prefixes=(PREFIX,)):
    for at, read in [(1, 0), (13, 0), (21, reads)]:
        for prefix in prefixes:
            observe(replay, at, read, prefix=prefix)


class ReplayTests(unittest.TestCase):
    def test_scoped_identity_and_prefix(self):
        for field in ROUTE._fields:
            with self.subTest(field=field):
                replay = run()
                warm(replay)
                other = ROUTE._replace(**{field: "other"})
                self.assertIsNone(replay.refresh(30, other, PREFIX))
                self.assertIsNone(replay.refresh(30, ROUTE, PREFIX + "!"))
                self.assertEqual(replay.refresh(30, ROUTE, PREFIX), 100)
                self.assertEqual(
                    observe(replay, 33, 0, route=other), Forecast(0, 600, 1300, 10)
                )
        self.assertIsNone(observe(run(), 0, route=ROUTE._replace(scope="")))

    def test_keyed_and_bounded_history(self):
        first, second = run(), run()
        for replay in (first, second):
            for tick in range(20):
                observe(replay, tick)
            self.assertEqual(next(iter(replay.history.values())).gaps, (1,) * MAX_GAPS)
            self.assertNotIn(PREFIX, repr(replay.history))
        self.assertNotEqual(first.history.keys(), second.history.keys())
        for i in range(MAX_PREFIXES):
            observe(first, 20, prefix=str(i))
        self.assertEqual(len(first.history), MAX_PREFIXES)
        self.assertEqual(observe(first, 21, 0), Forecast(0, 600, 1300, 10))  # evicted
        with redirect_stdout(io.StringIO()) as output:
            main()
        self.assertNotIn(PREFIX, output.getvalue())

    def test_unknown_invalid_and_measured_zero(self):
        for reads in (None, -1, 101):
            replay = run()
            warm(replay)
            self.assertIsNone(observe(replay, 22, reads))
            self.assertIsNone(replay.refresh(30, ROUTE, PREFIX))
            self.assertEqual(observe(replay, 31, 0), Forecast(0, 600, 1300, 10))

    def test_next_write_uses_only_closed_gaps(self):
        replay = run()
        observe(replay, 1, 0)
        self.assertEqual(observe(replay, 13, 0), Forecast(0, 1200, 1400, 10))
        self.assertEqual(observe(replay, 21), Forecast(100, 1300, 1500, 10))
        self.assertEqual(observe(replay, 33, 0), Forecast(0, 1900, 1600, 40))
        with self.assertRaises(ValueError):
            observe(replay, 32)
        # Same gaps but more expensive reads erase the advantage of the long TTL.
        expensive = run(replace(PRICES, read=4))
        warm(expensive)
        self.assertEqual(observe(expensive, 33, 0), Forecast(0, 2200, 2500, 10))

    def test_ttl_expiry_is_exclusive_and_tie_favors_short(self):
        replay = run(replace(PRICES, long_write=11))
        observe(replay, 0, 0)
        self.assertEqual(observe(replay, 10, 0), Forecast(0, 1200, 1200, 10))
        self.assertEqual(observe(replay, 50, 0), Forecast(0, 1800, 2300, 10))

    def test_no_ttl_support_or_refresh_permission(self):
        replay = run(replace(PRICES, allow_refresh=False))
        self.assertIsNone(
            observe(replay, 0, route=ROUTE._replace(provider="automatic"))
        )
        self.assertIsNone(observe(replay, 0, ttl=999))
        self.assertFalse(replay.history)
        warm(replay)
        self.assertIsNone(replay.refresh(30, ROUTE, PREFIX))
        self.assertEqual((replay.count_left, replay.spend_left), (2, 200))

    def test_refresh_requires_live_active_full_read_and_net_savings(self):
        for tick, idle, reads in [
            (29, 15, 100),
            (31, 15, 100),
            (30, 9, 100),
            (30, 15, 0),
            (30, 15, 99),
            (30, 15, None),
        ]:
            with self.subTest(tick=tick, idle=idle, reads=reads):
                replay = run(idle=idle)
                warm(replay, reads=reads)
                self.assertIsNone(replay.refresh(tick, ROUTE, PREFIX))
        for prices, gap in [(PRICES, 19), (replace(PRICES, read=3), 12)]:
            replay = run(prices, spend=1000)
            observe(replay, 0, 0)
            observe(replay, gap, 0)
            observe(replay, gap + 8)
            self.assertIsNone(replay.refresh(gap + 17, ROUTE, PREFIX))

    def test_refresh_uses_observed_ttl_not_forecast(self):
        replay = run(idle=50)
        observe(replay, 0, 0, ttl=40)
        observe(replay, 44, 0, ttl=40)
        self.assertEqual(observe(replay, 52, ttl=40), Forecast(100, 1300, 2700, 10))
        self.assertIsNone(replay.refresh(61, ROUTE, PREFIX))
        self.assertEqual(replay.refresh(91, ROUTE, PREFIX), 100)

    def test_once_per_observation_and_independent_global_caps(self):
        for count, spend in [(2, 200), (1, 200), (2, 199), (2, 100)]:
            replay = run(count=count, spend=spend)
            warm(replay, prefixes=(PREFIX, "second"))
            self.assertEqual(replay.refresh(30, ROUTE, PREFIX), 100)
            self.assertIsNone(replay.refresh(30, ROUTE, PREFIX))
            allowed = count == 2 and spend == 200
            self.assertEqual(
                replay.refresh(30, ROUTE, "second"), 100 if allowed else None
            )
            used = 2 if allowed else 1
            self.assertEqual(
                (replay.count_left, replay.spend_left),
                (count - used, spend - used * 100),
            )
