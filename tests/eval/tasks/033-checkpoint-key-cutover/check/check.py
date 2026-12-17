import json
import re
import sys
from pathlib import Path

REQUIRED_FILES = {
    "key-format": ["key.py"],
    "compatibility": ["legacy_owners.json", "read.py", "write.py"],
    "backfill": ["backfill.py", "legacy_owners.json"],
    "cutover": ["read.py", "tests/test_resume.py"],
    "retire": ["docs/checkpoints.md", "write.py"],
    "rollback": ["read.py", "write.py"],
}
OPTIONAL_FILES = {
    "key-format": ["tests/test_resume.py"],
    "compatibility": ["key.py", "tests/test_resume.py", "docs/checkpoints.md"],
    "backfill": ["key.py", "tests/test_resume.py"],
    "cutover": ["write.py"],
    "retire": ["read.py", "tests/test_resume.py", "key.py"],
    "rollback": ["backfill.py", "legacy_owners.json", "tests/test_resume.py", "key.py"],
}
ORDER = [
    ("key-format", "compatibility"),
    ("compatibility", "backfill"),
    ("backfill", "cutover"),
    ("cutover", "retire"),
    ("cutover", "rollback"),
]
CHECKS = {
    "ambiguous-owner",
    "mixed-versions",
    "newer-cursor",
    "unique-owner",
    "unknown-owner",
}
DECISIONS = {
    "unique-owner": "copy-to-owner",
    "ambiguous-owner": "manual-resolution",
    "unknown-owner": "manual-resolution",
    "newer-project-cursor": "keep-newer-cursor",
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
