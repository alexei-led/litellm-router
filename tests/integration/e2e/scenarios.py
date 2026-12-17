"""Synthetic tasks. The letter order matches src/service/internal/rating/wire.go."""

from dataclasses import dataclass
from pathlib import Path
from uuid import uuid4

ACTIVITIES = ("code", "debug", "explore", "plan", "review", "ops", "docs")
TIERS = ("micro", "low", "medium", "high")


@dataclass(frozen=True)
class Ask:
    activity: str
    prompt: str
    tier: str = "micro"
    tool: str = ""


@dataclass(frozen=True)
class Scenario:
    asks: tuple[Ask, ...]
    alias: str = "router/auto"


EXPLORE = Ask("explore", "What does the total function in cart.py do?")
PLAN = Ask(
    "plan",
    "Design a migration from integer cents to multiple currencies. Compare two rollout plans and their failure modes.",
    "medium",
)
REVIEW = Ask(
    "review",
    "Review cart.py for rounding, overflow and discount errors. Return ranked findings, not a patch.",
    "high",
)
MATRIX = (
    EXPLORE,
    PLAN,
    Ask(
        "code",
        "Implement a pure Python subtotal function for cart.py. Return only a patch.",
        "medium",
    ),
    Ask(
        "debug",
        "Diagnose why total([10,20]) returns 29 instead of 30. Explain the cause without a fix.",
        "low",
    ),
    REVIEW,
    Ask(
        "ops",
        "Execute only this operation: use Read to display the first line of cart.py.",
        tool="Read",
    ),
    Ask("docs", "Write a two-line README for this cart library.", "low"),
)
SCENARIOS = {
    "matrix": Scenario(MATRIX),
    **{
        name: Scenario((REVIEW,), f"router/{name}")
        for name in ("auto", "auto-cost", "auto-balanced", "auto-quality")
    },
    "cross": Scenario(
        (
            Ask(
                "explore",
                "Use Read on cart.py once. What is the function called?",
                tool="Read",
            ),
            PLAN,
            REVIEW,
        )
    ),
    "long": Scenario((*MATRIX, Ask("", "/compact"), EXPLORE)),
    "subagent": Scenario(
        (
            Ask(
                "explore",
                "Launch the fixture subagent with Agent to inspect cart.py and summarize its answer.",
                tool="Agent",
            ),
        )
    ),
}


def script(stack, ask: Ask, repo: Path):
    stack.classifier_script(
        {
            "route": chr(65 + TIERS.index(ask.tier)),
            "activity": chr(65 + ACTIVITIES.index(ask.activity or "explore")),
            "delay_ms": 0,
        }
    )
    if not ask.tool:
        stack.script({})
        return
    args = (
        {"file_path": str(repo / "cart.py")}
        if ask.tool == "Read"
        else {
            "subagent_type": "fixture",
            "description": "Inspect cart",
            "prompt": "Explain cart.py.",
        }
    )
    tool = {
        "type": "tool_use",
        "id": f"toolu_{uuid4().hex}",
        "name": ask.tool,
        "input": args,
    }
    action = {"once": True, "content": [tool], "stop_reason": "tool_use"}
    if ask.tool == "Read":
        action["thinking"] = "Synthetic reasoning"
    stack.script({"A": action})
