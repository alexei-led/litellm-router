"""Deterministic synthetic Messages sessions; no recorded traffic."""

import json
from dataclasses import dataclass

LANES = 100
STEPS = 20
ASK_STEPS = (0, 6, 12)
P50_BYTES = 8192
P99_BYTES = 65536


def encode(body):
    return json.dumps(body, separators=(",", ":"), ensure_ascii=True).encode()


@dataclass(frozen=True)
class Request:
    session: str
    step: int
    point: str
    body: bytes


class Mix:
    def __init__(self, namespace, *, claude_shape=False):
        self.namespace = namespace
        self.claude_shape = claude_shape
        self.history = {}

    def at(self, tick):
        lane = tick % LANES
        step = (tick // LANES + lane % STEPS) % STEPS
        if step == 0:
            self.history[lane] = []
        if lane not in self.history:
            return None  # Wait for this lane's first new ask during warmup.
        history = self.history[lane]
        epoch = (tick // LANES + lane % STEPS) // STEPS
        session = f"{self.namespace}-{lane}-{epoch}"
        if step in ASK_STEPS:
            point = "new_ask"
            if history:
                history.append({"role": "assistant", "content": "Synthetic reply."})
            history.append({"role": "user", "content": "Summarize the fixture result."})
        else:
            point = "review" if step == STEPS - 1 else "continuation"
            tool_id = f"toolu_fixture_{step}"
            history.extend(
                [
                    {
                        "role": "assistant",
                        "content": [
                            {
                                "type": "tool_use",
                                "id": tool_id,
                                "name": "Read",
                                "input": {},
                            }
                        ],
                    },
                    {
                        "role": "user",
                        "content": [
                            {
                                "type": "tool_result",
                                "tool_use_id": tool_id,
                                "content": "Synthetic tool result.",
                            }
                        ],
                    },
                ]
            )
        body = {
            "model": "router/auto",
            "max_tokens": 32,
            "stream": False,
            "system": "Synthetic workload. ",
            "messages": history,
            "tools": [{"name": "Read", "input_schema": {"type": "object"}}],
        }
        if self.claude_shape:
            # Match the top-level controls from the E6 Claude Code ingress capture.
            body["thinking"] = {"type": "adaptive", "display": "updates"}
            body["output_config"] = {"effort": "high"}
        # Two percent of lanes use the large body, so the nearest-rank p99
        # lands in that bucket. Static history permits paired byte sizes.
        target = P99_BYTES if lane < 2 else P50_BYTES
        padding = target - len(encode(body))
        if padding < 0:
            raise ValueError("session history exceeds the body-size bucket")
        body["system"] += "x" * padding
        return Request(session, step, point, encode(body))
