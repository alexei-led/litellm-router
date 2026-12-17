"""Offline prefix replay. All times and synthetic price units are integers."""

import hmac
import json
import os
from collections import OrderedDict
from dataclasses import dataclass
from typing import NamedTuple

MAX_PREFIXES = 4
MAX_GAPS = 8


def _nonnegative(*values: int) -> bool:
    return all(type(n) is int and n >= 0 for n in values)


class Route(NamedTuple):
    scope: str
    provider: str
    model: str
    deployment: str
    effort: str


@dataclass(frozen=True)
class Prices:
    short: int
    long: int
    short_write: int
    long_write: int
    read: int
    allow_refresh: bool = False

    def __post_init__(self):
        if (
            not _nonnegative(
                self.short, self.long, self.short_write, self.long_write, self.read
            )
            or not 0 < self.short < self.long
        ):
            raise ValueError("expected ordered TTLs and nonnegative prices")


@dataclass
class Observation:
    at: int
    tokens: int
    read_tokens: int
    ttl: int
    gaps: tuple[int, ...]
    reserved: bool = False

    def cost(self, ttl: int, write: int, read: int) -> int:
        # Start cold, then replay completed gaps under a sliding TTL.
        return self.tokens * (
            write + sum(read if gap < ttl else write for gap in self.gaps)
        )


class Forecast(NamedTuple):
    read_tokens: int
    short_cost: int
    long_cost: int
    next_ttl: int


class Replay:
    def __init__(
        self, providers: dict[str, Prices], *, count: int, spend: int, idle: int
    ):
        if not _nonnegative(count, spend, idle):
            raise ValueError("expected nonnegative integer limits")
        self.providers = providers.copy()
        self.count_left = count
        self.spend_left = spend
        self.idle = idle
        self.history: OrderedDict[bytes, Observation] = OrderedDict()
        self._key = os.urandom(32)
        self._now = 0

    def _event_key(self, at: int, route: Route, prefix: str) -> bytes:
        if not _nonnegative(at) or at < self._now:
            raise ValueError("replay must be chronological")
        self._now = at
        framed = json.dumps([route, prefix], ensure_ascii=False).encode()
        return hmac.digest(self._key, framed, "sha256")

    def observe(
        self,
        at: int,
        route: Route,
        prefix: str,
        *,
        tokens: int,
        read_tokens: int | None,
        ttl: int,
    ) -> Forecast | None:
        """Consume one settled fixture outcome; forecast only the NEXT write."""
        key = self._event_key(at, route, prefix)
        prices = self.providers.get(route.provider)
        previous = self.history.pop(key, None)
        if (
            not all(route)
            or not prefix
            or not prices
            or ttl not in (prices.short, prices.long)
        ):
            return None
        if (
            read_tokens is None
            or not _nonnegative(tokens, read_tokens)
            or not tokens
            or read_tokens > tokens
        ):
            return None  # Break the sample chain rather than infer a hit or a miss.

        gaps = ()
        if previous and previous.tokens == tokens:
            gaps = (*previous.gaps, at - previous.at)[-MAX_GAPS:]
        obs = Observation(at, tokens, read_tokens, ttl, gaps)
        self.history[key] = obs
        if len(self.history) > MAX_PREFIXES:
            self.history.popitem(last=False)

        short = obs.cost(prices.short, prices.short_write, prices.read)
        long = obs.cost(prices.long, prices.long_write, prices.read)
        return Forecast(
            read_tokens, short, long, prices.long if long < short else prices.short
        )

    def refresh(self, at: int, route: Route, prefix: str) -> int | None:
        """Reserve one simulated read and return its cost, or decline with None."""
        obs = self.history.get(self._event_key(at, route, prefix))
        prices = self.providers.get(route.provider)
        if not obs or not prices or prices.allow_refresh is not True or obs.reserved:
            return None
        age = at - obs.at
        if age != obs.ttl - 1 or age >= self.idle or obs.read_tokens != obs.tokens:
            return None

        # Conditional on no return yet, how many past gaps would one read bridge?
        remaining = [gap for gap in obs.gaps if gap > age]
        bridged = sum(obs.ttl <= gap < age + obs.ttl for gap in remaining)
        write = prices.short_write if obs.ttl == prices.short else prices.long_write
        cost = obs.tokens * prices.read
        if bridged * obs.tokens * (write - prices.read) <= len(remaining) * cost:
            return None
        if self.count_left < 1 or cost > self.spend_left:
            return None
        self.count_left -= 1
        self.spend_left -= cost
        obs.reserved = True
        return cost
