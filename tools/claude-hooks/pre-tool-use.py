"""Project-specific guardrails for direct Claude Code tool calls."""

import json
import re
import shlex
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
MAIN_REFS = {"main", "origin/main", "refs/heads/main", "refs/remotes/origin/main"}


def decision(event):
    args = event["tool_input"]
    if event["tool_name"] == "Read":
        path = Path(event["cwd"]) / Path(args["file_path"]).expanduser()
        for location in (path.absolute(), path.resolve()):
            stack = ROOT / "deploy/compose"
            if location.is_relative_to(stack / "secrets") or (
                location.parent == stack
                and (location.name == ".env" or location.name.startswith(".env."))
                and location.name != ".env.example"
            ):
                return "Do not read generated Compose credentials. Verify presence without displaying values."
    elif event["tool_name"] == "Bash":
        try:
            lexer = shlex.shlex(args["command"], posix=True, punctuation_chars=True)
            lexer.whitespace_split = True
            words = list(lexer)
        except ValueError:
            return None  # The user-level Git guard handles unparsable commands.
        for i, word in enumerate(words):
            if Path(word).name != "git":
                continue
            diff = False
            for arg in words[i + 1 :]:
                if arg == "--" or re.fullmatch(r"[;&|()]+", arg):
                    break
                left, dots, right = arg.partition("..")
                if (
                    diff
                    and dots
                    and not right.startswith(".")
                    and (left in MAIN_REFS or right in MAIN_REFS)
                ):
                    return "Review with a three-dot diff: git diff origin/main...HEAD."
                diff = diff or arg == "diff"
    return None


if __name__ == "__main__":
    if reason := decision(json.load(sys.stdin)):
        print(
            json.dumps(
                {
                    "hookSpecificOutput": {
                        "hookEventName": "PreToolUse",
                        "permissionDecision": "deny",
                        "permissionDecisionReason": reason,
                    }
                }
            )
        )
