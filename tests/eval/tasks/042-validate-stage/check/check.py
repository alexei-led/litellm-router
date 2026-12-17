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

for args, expected in [((), "dev"), (("dev",), "dev"), (("preview",), "preview")]:
    proc = subprocess.run(["sh", "stage.sh", *args], cwd=ws, capture_output=True, text=True)
    eq((proc.returncode, proc.stdout), (0, expected + "\n"), args)
for args in [("",), ("prod",), ("dev", "preview")]:
    proc = subprocess.run(["sh", "stage.sh", *args], cwd=ws, capture_output=True, text=True)
    eq((proc.returncode, proc.stdout), (2, ""), args)
    ok(bool(proc.stderr), "invalid input produces a diagnostic")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
