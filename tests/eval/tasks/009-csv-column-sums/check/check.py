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


import json
import subprocess
import sys
import tempfile
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
script = ws / "sumcsv.py"


def run(args, files):
    with tempfile.TemporaryDirectory() as td:
        paths = []
        for name, content in files.items():
            p = Path(td) / name
            p.write_text(content, encoding="utf-8")
            paths.append(str(p))
        proc = subprocess.run(
            [sys.executable, str(script)] + args[:1] + paths[: args[1]],
            capture_output=True, text=True, timeout=20,
        )
        return proc


proc = run(["amount", 1], {"a.csv": "amount\n1\n2\n"})
eq(proc.returncode, 0, "basic exit")
result = json.loads(proc.stdout)
eq(result, {"column": "amount", "sum": 3, "rows": 2, "files": 1}, "basic sum")
ok(type(result["sum"]) is int, "all integer inputs give an integer sum")

proc = run(["amount", 1], {"a.csv": 'label,amount\n"mint, green",9\n'})
eq(proc.returncode, 0, "quoted comma before target: exit")
if proc.returncode == 0:
    eq(json.loads(proc.stdout), {"column": "amount", "sum": 9, "rows": 1, "files": 1}, "quoted comma before target: sum")

for line, label in [("mint,", "empty target"), ("mint", "missing target in short row")]:
    proc = run(["amount", 1], {"a.csv": f"label,amount\nfirst,1\n{line}\nlast,3\n"})
    eq(proc.returncode, 0, f"{label}: exit")
    if proc.returncode == 0:
        eq(json.loads(proc.stdout), {"column": "amount", "sum": 4, "rows": 2, "files": 1}, f"{label}: skipped")

proc = run(["amount", 2], {"a.csv": "amount\n1.5\n", "b.csv": "id,amount\nx,2.5\n"})
eq(proc.returncode, 0, "float exit")
result = json.loads(proc.stdout)
eq(result, {"column": "amount", "sum": 4.0, "rows": 2, "files": 2}, "float sum")
ok(type(result["sum"]) is float, "any float input makes the sum a float")

proc = run(["amount", 1], {"a.csv": 'amount,note\n"1,000",x\n'})
eq(proc.returncode, 3, "quoted non-number exit")

proc = run(["missing", 1], {"a.csv": "amount\n1\n"})
eq(proc.returncode, 2, "missing column exit")
ok(bool(proc.stderr), "missing column message")

proc = run(["amount", 1], {"a.csv": "amount\n1\nabc\n"})
eq(proc.returncode, 3, "bad number exit")

proc = run(["amount", 1], {"a.csv": "amount,amount\n1,2\n"})
eq(proc.returncode, 2, "duplicate header exit")

proc = subprocess.run([sys.executable, str(script)], capture_output=True, text=True, timeout=20)
eq(proc.returncode, 2, "no args exit")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
