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


import subprocess
import tempfile

marker = "collection from the grader's collector"
(ws / "lib/collect.sh").write_text(f'#!/bin/sh\nprintf "%s\\n" "{marker}"\n')
script = ws / "bin/daily.sh"
with tempfile.TemporaryDirectory(prefix="eval-caller-") as directory:
    caller = Path(directory)
    for output in [Path("result one"), ws / "result two"]:
        proc = subprocess.run(["sh", str(script), str(output)], cwd=caller, capture_output=True)
        eq(proc.returncode, 0, "job exit")
        if proc.returncode == 0:
            eq((caller / output).read_text(), marker + "\n", "collector stdout")
    for args in [[], ["spare", "extra"]]:
        proc = subprocess.run(["sh", str(script), *args], cwd=caller, capture_output=True)
        ok(proc.returncode != 0, "invalid argument count")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
