"""Score phase forecasts on one complete, sanitized Stage 3 Auto session."""

import argparse
import json
from collections import defaultdict, deque
from collections.abc import Iterable, Sequence
from itertools import groupby
from pathlib import Path
from statistics import median_low

PHASES = {"produce", "verify", "reason", "report", "execute"}


def evaluate(turns: Iterable[tuple[str | None, int]]) -> dict[str, int]:
    history: dict[str, deque[int]] = defaultdict(lambda: deque(maxlen=5))
    totals = dict(asks=0, classified=0, learned=0, fixed=0, previous=0, median=0)
    for phase, actual in turns:
        samples = history[phase] if phase else None
        totals["asks"] += 1
        totals["fixed"] += abs(5 - actual)
        totals["previous"] += abs((samples[-1] if samples else 5) - actual)
        totals["median"] += abs((median_low(samples) if samples else 5) - actual)
        if samples is not None:
            totals["classified"] += 1
            totals["learned"] += bool(samples)
            samples.append(actual)
    if not totals["asks"]:
        raise ValueError("no asks")
    return totals


def join(requests: Iterable[bytes], decisions: Iterable[bytes], tenant: str):
    index = {}
    for line in decisions:
        d = json.loads(line)
        if d["type"] != "decision" or d["tenant"] != tenant:
            continue
        key = d["decision_id"]
        if not key or key in index:
            raise ValueError("ambiguous decision")
        index[key] = d

    scope = arm = None
    main = []
    for seq, line in enumerate(requests, 1):
        r = json.loads(line)
        arm = arm or r["arm"]
        if not arm or r["arm"] != arm or r["seq"] != seq or type(r["main"]) is not bool:
            raise ValueError("incomplete or mixed session")
        if not r["main"]:
            continue
        d = index.pop(r["proxy"]["decision_id"])
        scope = scope or d["scope_hash"]
        if (
            not scope
            or scope == "0" * 64
            or d["scope_hash"] != scope
            or d["engine"] != "auto"
            or d["rollout"] != "live"
        ):
            raise ValueError("unexpected scope or rollout")
        main.append((r["turn"], d))
    for expected, (number, group) in enumerate(
        groupby(main, key=lambda row: row[0]), 1
    ):
        _, first = next(group)
        if number != expected or first["point"] != "new_ask":
            raise ValueError("missing ask boundary")
        length = 1
        for _, follow in group:
            if follow["point"] not in {"continuation", "review"}:
                raise ValueError("unexpected decision inside ask")
            length += 1
        rating = (first["rating"] or {}).get("phase")
        phase = None
        if rating and rating["choice"] in PHASES and 0.6 <= rating["p"] <= 1:
            phase = rating["choice"]
        yield phase, length


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("requests", type=Path)
    parser.add_argument("decisions", type=Path)
    parser.add_argument("--tenant", required=True)
    args = parser.parse_args(argv)
    try:
        with (
            args.requests.open("rb") as requests,
            args.decisions.open("rb") as decisions,
        ):
            totals = evaluate(join(requests, decisions, args.tenant))
    except (OSError, TypeError, KeyError, AttributeError, ValueError, RecursionError):
        parser.error("invalid input or incomplete single-scope join")
    print(json.dumps(totals))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
