import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


import subprocess

path = ws / "out with spaces" / "nested"
for _ in range(2):
    proc = subprocess.run(["sh", "release.sh", str(path)], cwd=ws, capture_output=True)
    eq(proc.returncode, 0, "release exit")
    if proc.returncode == 0:
        eq((path / "status").read_text(), "ready\n", "status")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
