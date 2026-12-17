"""Check exit and deny behavior against sample Claude Code tool payloads."""

import json
import subprocess
import sys
from pathlib import Path

script = Path(__file__).with_name("pre-tool-use.py")
root = script.resolve().parents[2]
for tool, field, value, deny in (
    ("Bash", "command", "git diff origin/main..HEAD", True),
    ("Bash", "command", "git -C . diff --stat 'HEAD..refs/heads/main'", True),
    ("Bash", "command", "git diff origin/main...HEAD", False),
    ("Bash", "command", "git diff base..HEAD", False),
    ("Bash", "command", "git diff -- main..HEAD", False),
    ("Bash", "command", "git log origin/main..HEAD", False),
    ("Read", "file_path", "deploy/compose/.env", True),
    ("Read", "file_path", "deploy/compose/.env.temporary", True),
    ("Read", "file_path", str(root / "deploy/compose/secrets/router-hmac"), True),
    ("Read", "file_path", "deploy/compose/secrets/redis-tls/server.key", True),
    ("Read", "file_path", "deploy/compose/.env.example", False),
):
    result = subprocess.run(
        [sys.executable, "-I", script],
        check=True,
        capture_output=True,
        text=True,
        input=json.dumps(
            {"tool_name": tool, "tool_input": {field: value}, "cwd": str(root)}
        ),
    )
    if deny:
        output = json.loads(result.stdout)["hookSpecificOutput"]
        assert output["hookEventName"] == "PreToolUse", value
        assert output["permissionDecision"] == "deny", value
    else:
        assert not result.stdout, value
print("Claude hook: 11 payloads passed")
