"""In-memory ordering stub and an operation journal for Lua replay."""

import base64
import hashlib
import hmac
import json
import secrets
import threading
import time
import uuid

ALIAS_DEFAULT = "route-a"


def canonical(value):
    return json.dumps(
        value, ensure_ascii=False, separators=(",", ":"), sort_keys=True
    ).encode()


def digest(value):
    return hashlib.sha256(canonical(value)).hexdigest()


def apply(state, op):
    """E3 slice only: no real policy, TTL clock, holds or cache usage."""
    action, attempt = op["action"], op["attempt"]
    pending = state["pend"]
    if action == "begin":
        lineage = op["lineage"]
        old = state.get("lin")
        same = old == lineage
        forward = (
            old
            and lineage["c"] > old["c"]
            and op["prefixes"].get(str(old["c"])) == old["h"]
        )
        reset = old is not None and not same and not forward
        if reset:
            for field in ("pin", "lease"):
                state.pop(field, None)
            pending.clear()
            state["prov"].clear()
        state["lin"] = lineage
        state["n"] += 1
        state["ver"] += 1
        seq = state["n"]
        peer = max(pending.values(), key=lambda entry: entry["seq"], default=None)
        pin = state.get("pin", {})
        if same and peer and peer["c"] == lineage["c"]:
            model = peer["m"]
        elif (op["ask"] or reset) and not state.get("lease") and not op["retry"]:
            state["lease"] = attempt
            return {"mode": "decide", "seq": seq, "ver": state["ver"]}
        elif (
            forward
            and peer
            and peer["c"] == lineage["c"] - 2
            and peer["seq"] > pin.get("seq", 0)
        ):
            model = peer["m"]
        else:
            model = pin.get("m", ALIAS_DEFAULT)
        add_pending(pending, attempt, model, seq, lineage["c"])
        return {"mode": "pinned", "model": model, "seq": seq}
    if action == "commit":
        if state["ver"] != op["ver"] or state.get("lease") != attempt:
            if state.get("lease") == attempt:
                del state["lease"]
                state["ver"] += 1
            return {"mode": "conflict"}
        add_pending(pending, attempt, op["model"], op["seq"], state["lin"]["c"])
        del state["lease"]
        state["ver"] += 1
        return {"mode": "committed", "model": op["model"], "seq": op["seq"]}
    entry = pending.get(attempt)
    if not entry or entry["seq"] != op["seq"]:
        return {"effect": "unknown"}
    if op["kind"] == "failure":
        return {"effect": "retained"}
    del pending[attempt]
    state["ver"] += 1
    if op["kind"] == "apply_rejected":
        return {"effect": "rejected"}
    if entry["seq"] < state.get("pin", {}).get("seq", 0):
        return {"effect": "stale"}
    model = op["served"]
    state["pin"] = {"m": model, "seq": entry["seq"]}
    state["prov"][str(entry["c"])] = op["fingerprint"]
    return {"effect": "settled"}


def add_pending(pending, attempt, model, seq, count):
    pending[attempt] = {"m": model, "seq": seq, "c": count}
    if len(pending) > 4:
        del pending[min(pending, key=lambda key: pending[key]["seq"])]


class Service:
    def __init__(self, log):
        self.log = log
        self.lock = threading.Lock()
        self.states = {}
        self.labels = {}
        self.key = secrets.token_bytes(32)
        self.overlap = threading.Event()
        self.released = threading.Event()

    def emit(self, **fields):
        print(
            json.dumps({"ns": time.monotonic_ns(), **fields}, ensure_ascii=False),
            file=self.log,
            flush=True,
        )

    def step(self, session, **op):
        state = self.states.setdefault(
            session, {"n": 0, "ver": 0, "pend": {}, "prov": {}}
        )
        result = apply(state, op)
        self.emit(event="state", session=session, op=op, result=result, snapshot=state)
        return result

    def receipt(self, scope, attempt, seq):
        data = scope + uuid.UUID(attempt).bytes + seq.to_bytes(8, "big")
        return (
            base64.urlsafe_b64encode(data + hmac.digest(self.key, data, "sha256")[:16])
            .decode()
            .rstrip("=")
        )

    def decode(self, token):
        raw = base64.urlsafe_b64decode(token + "=" * (-len(token) % 4))
        data, mac = raw[:-16], raw[-16:]
        if len(data) != 56 or not hmac.compare_digest(
            mac, hmac.digest(self.key, data, "sha256")[:16]
        ):
            raise ValueError("bad receipt")
        return (
            self.labels[data[:32]],
            str(uuid.UUID(bytes=data[32:48])),
            int.from_bytes(data[48:], "big"),
        )

    def route(self, session, attempt, messages, replica):
        count = len(messages)
        prefixes = {str(c): digest(messages[: c - 1]) for c in range(1, count + 1, 2)}
        arg = {
            "attempt": attempt,
            "lineage": {"c": count, "h": prefixes[str(count)]},
            "prefixes": prefixes,
            "ask": messages[-1]["content"][0]["type"] == "text",
            "retry": False,
        }
        scope = hashlib.sha256(
            f"mock\x1fmock\x1fmock\x1f{session}\x1fmain".encode()
        ).digest()
        with self.lock:
            self.labels[scope] = session
            self.emit(
                event="route",
                session=session,
                attempt=attempt,
                count=count,
                replica=replica,
            )
            route = self.step(session, action="begin", **arg)
        if session == "overlap" and count == 3:
            if replica == "1":
                self.overlap.set()
                assert self.released.wait(5), "second proxy did not reach begin"
            else:
                self.released.set()
        if route["mode"] == "decide":
            model = (
                "missing-group"
                if session == "reject"
                else "route-a"
                if session.startswith("fallback")
                or (session == "overlap" and count == 3)
                else "route-b"
            )
            with self.lock:
                route = self.step(
                    session,
                    action="commit",
                    attempt=attempt,
                    model=model,
                    seq=route["seq"],
                    ver=route["ver"],
                )
                if route["mode"] == "conflict":
                    route = self.step(
                        session, action="begin", **(arg | {"retry": True})
                    )
        model = route["model"]
        delay = (
            0.4
            if count == 1 and session in {"forced", "fallback-race", "reverse"}
            else 0
        )
        return {
            "model": model,
            "delay": delay,
            "fallback": "route-b"
            if session.startswith("fallback") and model == "route-a"
            else None,
            "receipt": self.receipt(scope, attempt, route["seq"]),
        }

    def report(self, event, receipt, replica, **body):
        with self.lock:
            session, attempt, seq = self.decode(receipt)
            self.emit(
                event=event,
                session=session,
                attempt=attempt,
                seq=seq,
                replica=replica,
                **body,
            )
            if event == "outcome":
                self.step(
                    session,
                    action="settle",
                    attempt=attempt,
                    seq=seq,
                    kind=body["kind"],
                    served=(body.get("served") or {}).get("model_group"),
                    fingerprint=body.get("output_fingerprint"),
                )
                if (
                    session == "duplicate"
                    and body["kind"] == "success"
                    and replica == "1"
                ):
                    return receipt, body
        return None
