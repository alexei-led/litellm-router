"""Describe recorded Stage 3 request windows. No policy or provider calls."""

import argparse
import json
import math
import re
from collections import defaultdict
from dataclasses import dataclass
from itertools import groupby, pairwise
from operator import attrgetter
from pathlib import Path
from statistics import median

CLASSES = ("input", "cache_read", "cache_write", "output")


def label(value):
    if not isinstance(value, str) or not re.fullmatch(r"[\w./-]{1,128}", value):
        raise ValueError("invalid label")
    return value


def integer(value):
    if type(value) is not int or not 0 <= value < 2**63:
        raise ValueError("invalid counter")
    return value


def money(value):
    if value is None:
        return None
    if type(value) not in (int, float) or not math.isfinite(value) or value < 0:
        raise ValueError("invalid cost")
    return value


def routing_point(row):
    for source, key, values in (
        ("proxy", "point", ("new_ask", "review", "continuation")),
        ("router", "kind", ("start", "review", "observed")),
    ):
        record = row.get(source)
        if record is not None and record.get(key) in values:
            return f"{source}.{record[key]}"
    return None


@dataclass
class Request:
    turn: int
    model: str | None
    effort: str | None
    failed: bool
    start: int
    end: int | None
    point: str | None
    tokens: dict[str, int] | None
    usd: float | None
    parts: dict[str, float | None]

    @property
    def input_write_usd(self):
        uncached, write = self.parts["input"], self.parts["cache_write"]
        if uncached is not None and write is not None:
            return math.fsum((uncached, write))
        return None


def parse(row):
    cost = row.get("cost")
    if cost is None:
        cost = {}
    tokens = cost.get("tokens")
    if tokens is not None:
        tokens = {key: integer(tokens[key]) for key in CLASSES}
    parts = cost.get("usd_by_class")
    if parts is None:
        parts = {}
    parts = {key: money(parts.get(key)) for key in CLASSES}
    usd = money(cost.get("usd"))
    known = [value for value in parts.values() if value is not None]
    if usd is not None and len(known) == len(CLASSES):
        if not math.isclose(usd, math.fsum(known)):
            raise ValueError("inconsistent cost")
    start = integer(row["start_ms"])
    end = row.get("end_ms")
    if end is not None and integer(end) < start:
        raise ValueError("negative duration")
    if row["error"] is not None and not isinstance(row["error"], str):
        raise ValueError("invalid error")
    return Request(
        integer(row["turn"]),
        label(row["served_model"]) if row["served_model"] is not None else None,
        label(row["effort"]) if row.get("effort") is not None else None,
        row["error"] is not None,
        start,
        end,
        routing_point(row),
        tokens,
        usd,
        parts,
    )


def subtotal(values):
    known = [v for v in values if v is not None]
    return math.fsum(known) if known or not values else None


def work(rows):
    priced = [r for r in rows if r.usd is not None]
    usage = [r.tokens for r in rows if r.tokens is not None]
    gross = [r.input_write_usd for r in rows]
    return {
        "requests": len(rows),
        "priced": len(priced),
        "unpriced": len(rows) - len(priced),
        "zero_usd": sum(r.usd == 0 for r in priced),
        "missing_usage": len(rows) - len(usage),
        "known_tokens": {
            key: sum(t[key] for t in usage) if usage or not rows else None
            for key in CLASSES
        },
        "priced_output_tokens": sum(r.tokens["output"] for r in priced)
        if all(r.tokens is not None for r in priced) and priced
        else None,
        "known_model_usd": subtotal([r.usd for r in rows]),
        "known_input_write_usd": subtotal(gross),
        "missing_input_write_usd": gross.count(None),
        "usd_by_class": {
            key: math.fsum(r.parts[key] for r in rows)
            if all(r.parts[key] is not None for r in rows)
            else None
            for key in CLASSES
        },
    }


def gap(previous, current):
    return current.start - previous.end if previous.end is not None else None


def leg(previous, current):
    return {
        "from_model": previous.model,
        "to_model": current.model,
        "from_effort": previous.effort,
        "to_effort": current.effort,
        "gap_ms": gap(previous, current),
        "tokens": current.tokens,
        "usd_by_class": current.parts,
        "input_write_usd": current.input_write_usd,
        "model_usd": current.usd,
    }


def windows(blocks, key):
    changed, events = [], []
    for block in blocks:
        runs = [list(run) for _, run in groupby(block, key)]
        for i, (before, target) in enumerate(pairwise(runs)):
            changed.append(target[0])
            event = {
                "entry": leg(before[-1], target[0]),
                "target_requests": len(target),
            }
            # Only a direct reversal closes the window. A-B-C-A is not A-B-A.
            if i + 2 < len(runs) and key(runs[i + 2][0]) == key(before[-1]):
                after = runs[i + 2][0]
                event["return"] = leg(target[-1], after)
                event["away_ms"] = gap(before[-1], after)
            events.append(event)
    return {
        **work(changed),
        "returns": sum("return" in e for e in events),
        "windows": events,
    }


def transitions(rows):
    served = groupby(rows, lambda r: not r.failed and r.model is not None)
    same_model = groupby(rows, lambda r: r.model if not r.failed and r.effort else None)
    return {
        "model": windows(
            (block for valid, block in served if valid), attrgetter("model")
        ),
        "effort_only": windows(
            (block for model, block in same_model if model), attrgetter("effort")
        ),
    }


def horizons(rows):
    samples = defaultdict(list)
    for _, turn in groupby(rows, lambda r: r.turn):
        for remaining, row in enumerate(reversed(list(turn)), 1):
            if row.point:
                samples[row.point].append(remaining)
    return {
        point: {"n": len(values), "median": median(values), "max": max(values)}
        for point, values in sorted(samples.items())
    }


def replay(lines):
    arm, rows, background = None, [], 0
    for n, line in enumerate(lines, 1):
        try:
            row = json.loads(line)
            if integer(row["seq"]) != n or type(row["main"]) is not bool:
                raise ValueError("invalid sequence or stream")
            arm = arm or label(row["arm"])
            if row["arm"] != arm:
                raise ValueError("mixed arms")
            if not row["main"]:
                background += 1
                continue
            request = parse(row)
            if rows and (
                request.turn < rows[-1].turn or request.start < rows[-1].start
            ):
                raise ValueError("out of order")
            rows.append(request)
        except (
            ValueError,
            KeyError,
            AttributeError,
            TypeError,
            OverflowError,
            RecursionError,
        ):
            raise ValueError(f"invalid request at line {n}") from None
    if not rows:
        raise ValueError("no main requests")
    report = {
        "arm": arm,
        "background_excluded": background,
        "failed": sum(r.failed for r in rows),
        "missing_model": sum(r.model is None for r in rows),
        "main": work(rows),
        **transitions(rows),
    }
    if points := horizons(rows):
        report["remaining_in_turn_by_point"] = points
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("requests", nargs="+", type=Path)
    args = parser.parse_args()
    reports = []
    for i, path in enumerate(args.requests, 1):
        try:
            with path.open("rb") as lines:
                reports.append(replay(lines))
        except ValueError as error:
            parser.error(f"input {i}: {error}")
        except (OSError, OverflowError):
            parser.error(f"input {i}: unreadable file or numeric overflow")
    print(json.dumps(reports, indent=2, allow_nan=False))


if __name__ == "__main__":
    main()
