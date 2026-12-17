import json
import re
import sys
from pathlib import Path

REQUIRED_FILES = {
    "expand": ["schema/stock.json", "warehouse/write.py"],
    "backfill": ["scripts/snapshot.py", "tests/test_snapshot.py"],
    "switch-reader": ["warehouse/read.py", "workers/reorder.py"],
    "retire-legacy": ["docs/export.md", "schema/stock.json", "warehouse/write.py"],
    "rollback": ["warehouse/read.py", "warehouse/write.py"],
}
OPTIONAL_FILES = {
    "expand": ["docs/export.md", "tests/test_snapshot.py", "workers/reorder.py"],
    "backfill": ["schema/stock.json"],
    "switch-reader": ["tests/test_snapshot.py"],
    "retire-legacy": [
        "warehouse/read.py",
        "tests/test_snapshot.py",
        "workers/reorder.py",
    ],
    "rollback": [
        "schema/stock.json",
        "scripts/snapshot.py",
        "tests/test_snapshot.py",
        "workers/reorder.py",
    ],
}
ORDER = [
    ("expand", "backfill"),
    ("expand", "switch-reader"),
    ("backfill", "switch-reader"),
    ("switch-reader", "retire-legacy"),
    ("switch-reader", "rollback"),
]
CHECKS = {"mixed-versions", "reserved-stock", "rollback-with-new-writes", "old-row"}
DECISIONS = {
    "legacy-row": "qty-as-on-hand-zero-reserved",
    "dual-write-qty": "on-hand-minus-reserved",
    "rollback-after-retirement": "restore-qty-before-old-readers",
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
