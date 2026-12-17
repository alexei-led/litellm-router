import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


def ok(cond, label):
    if not cond:
        fails.append(label)


import re
import shlex

text = (ws / "README.md").read_text()
examples = re.findall(r"^```(?:sh|bash|shell)\s*\n([^`]+)```", text, re.M | re.I)
eq(len(examples), 1, "one shell example")
if examples:
    argv = shlex.split(examples[0])
    ok(len(argv) == 3 and argv[0].startswith("python") and argv[1].removeprefix("./") == "main.py" and argv[2] == "status", "valid status invocation")
ok(not re.search(r"main\.py\s+health", text, re.I), "stale command removed")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
