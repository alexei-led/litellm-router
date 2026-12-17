import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


import subprocess
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
script = ws / "join_args.sh"


def run(*args):
    return subprocess.run(["sh", str(script), *args], capture_output=True, text=True, timeout=20)


proc = run("one", "two three", "*", "semi;colon")
eq(proc.returncode, 0, "exit")
eq(proc.stdout, "one\ntwo three\n*\nsemi;colon\n", "verbatim arguments")

proc = run()
eq(proc.returncode, 0, "no arguments exit")
eq(proc.stdout, "", "no arguments output")

proc = run("--count", "a b", "", "c")
eq(proc.returncode, 0, "count exit")
eq(proc.stdout, "3\n", "count output")

proc = run("--count")
eq(proc.stdout, "0\n", "count zero")

proc = run("--count", "x", "y")
eq(proc.stdout, "2\n", "count two")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
