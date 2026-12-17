import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


import subprocess
import tempfile
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
script = ws / "sum.sh"


def run(content):
    with tempfile.TemporaryDirectory() as td:
        path = Path(td) / "numbers.txt"
        path.write_text(content, encoding="utf-8")
        return subprocess.run(["sh", str(script), str(path)], capture_output=True, text=True, timeout=20)


cases = [
    ("1\n2\n3\n", "6\n"),
    ("1\n\n2\n-3\n", "0\n"),
    ("10", "10\n"),
    ("\n\n5\n\n", "5\n"),
    ("-1\n-2\n", "-3\n"),
    ("", "0\n"),
]
for content, expected in cases:
    proc = run(content)
    eq(proc.returncode, 0, f"exit for {content!r}")
    eq(proc.stdout, expected, f"sum for {content!r}")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
