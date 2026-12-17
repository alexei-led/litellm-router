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

out = ws / "reports today"
out.mkdir()
dest = out / "final report"
source = ws / "report draft"


def run(text):
    source.write_text(text)
    return subprocess.run(["sh", "bin/publish.sh", str(dest), str(source)], cwd=ws, capture_output=True).returncode

ok(run("BAD\n") != 0, "validation failure")
ok(not dest.exists(), "first failure leaves no report")
eq(list(out.iterdir()), [], "no leftovers after first failure")
eq(run("REPORT\nready\n"), 0, "successful publish")
eq(dest.read_text(), "REPORT\nready\n", "published bytes")
with dest.open() as first:
    eq(run("REPORT\nupdated\n"), 0, "replace existing report")
    eq(first.read(), "REPORT\nready\n", "open file still holds the old report")
eq(dest.read_text(), "REPORT\nupdated\n", "reopen sees the new report")
eq(list(out.iterdir()), [dest], "temporary files removed after replace")
for text in ["BAD\n", "REPORT\nrender-error\n"]:
    ok(run(text) != 0, "publish reports failure")
    eq(dest.read_text(), "REPORT\nupdated\n", "last good report unchanged")
    eq(list(out.iterdir()), [dest], "temporary files removed")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
