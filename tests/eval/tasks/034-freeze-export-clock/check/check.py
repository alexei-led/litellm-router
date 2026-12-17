import json
import re
import sys
from pathlib import Path

REQUIRED_FILES = {
    "characterize": ["monitor.py", "one_row.py", "tests/test_export.py"],
    "accept-timestamp": ["manifest.py", "rows.py"],
    "wire-batch": ["export.py", "manifest.py", "rows.py"],
    "verify": ["docs/export.md", "tests/test_export.py"],
    "rollback": ["export.py"],
}
OPTIONAL_FILES = {
    "characterize": ["export.py", "manifest.py", "rows.py"],
    "accept-timestamp": [
        "tests/test_export.py",
        "one_row.py",
        "monitor.py",
        "export.py",
    ],
    "wire-batch": ["tests/test_export.py", "one_row.py", "monitor.py"],
    "verify": ["one_row.py", "monitor.py"],
    "rollback": ["tests/test_export.py"],
}
ORDER = [
    ("characterize", "accept-timestamp"),
    ("accept-timestamp", "wire-batch"),
    ("wire-batch", "verify"),
    ("wire-batch", "rollback"),
]
CHECKS = {"fixed-clock-rerun", "standalone-calls", "midnight-boundary"}
DECISIONS = {
    "batch-clock": "one-reading-at-entry",
    "standalone-caller": "keep-existing-call",
    "midnight-boundary": "all-use-entry-time",
}


def norm(text):
    return " ".join(text.split()).casefold()


def check():
    text = (Path(sys.argv[1]) / "plan.md").read_text()
    match = re.search(r"(?ims)^```json[ \t]*\n(.*?)^```[ \t]*\s*\Z", text)
    if not match or not text[: match.start()].strip():
        sys.exit("plan.md needs prose and a final JSON block")
    data = json.loads(match[1])
    steps = data["steps"]
    ids = [norm(step["id"]) for step in steps]
    if len(ids) != len(REQUIRED_FILES) or set(ids) != REQUIRED_FILES.keys():
        sys.exit("steps missing or duplicated")
    for step, step_id in zip(steps, ids):
        paths = {norm(path) for path in step["files"]}
        required = {norm(path) for path in REQUIRED_FILES[step_id]}
        allowed = required | {norm(path) for path in OPTIONAL_FILES.get(step_id, [])}
        if not required <= paths <= allowed:
            sys.exit(f"{step_id}: missing or unrelated files")
    for before, after in ORDER:
        if ids.index(before) >= ids.index(after):
            sys.exit(f"{before} must precede {after}")
    if {norm(item) for item in data["checks"]} != CHECKS:
        sys.exit("validation scenarios missing or unknown")
    if {
        norm(case): norm(outcome) for case, outcome in data.get("decisions", {}).items()
    } != DECISIONS:
        sys.exit("missing or incorrect rollout decisions")


check()
