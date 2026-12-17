import json
import re
import sys
from pathlib import Path

REQUIRED_FILES = {
    "compatible": ["cli.py", "tests/test_export.py"],
    "migrate": ["README.md", "daily.sh"],
    "remove": ["cli.py", "tests/test_export.py"],
    "rollback": ["cli.py"],
}
OPTIONAL_FILES = {
    "compatible": ["README.md", "daily.sh"],
    "migrate": ["tests/test_export.py"],
    "remove": ["README.md", "daily.sh"],
    "rollback": ["tests/test_export.py", "daily.sh"],
}
ORDER = [("compatible", "migrate"), ("migrate", "remove"), ("remove", "rollback")]
CHECKS = {"legacy-flag", "new-flag", "scheduled-job"}
DECISIONS = {
    "compatible-parser": "accept-both",
    "removal-gate": "after-compatibility-release",
    "remove-rollback": "restore-both",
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
