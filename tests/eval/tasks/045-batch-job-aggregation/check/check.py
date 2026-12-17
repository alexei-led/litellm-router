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

script = ws / "bin/batch.sh"


def run(folder):
    proc = subprocess.run(["sh", str(script), folder.name], cwd=folder.parent, capture_output=True, text=True)
    return proc.returncode, proc.stdout


with tempfile.TemporaryDirectory(prefix="eval-caller-") as directory:
    folder = Path(directory) / "jobs today"
    folder.mkdir()
    (folder / "dir.job").mkdir()
    (folder / "other.txt").write_text("ignore\n")
    eq(run(folder), (0, "succeeded=0 failed=0\n"), "no jobs")
    (folder / "c last.job").write_text("last\n")
    (folder / "a first.job").write_text("first\n")
    (folder / "b fail.job").write_text("reject\n")
    eq(run(folder), (1, "first\nreject\nlast\nsucceeded=2 failed=1\n"), "continue after error")
    (folder / "b fail.job").unlink()
    eq(run(folder), (0, "first\nlast\nsucceeded=2 failed=0\n"), "all successful")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
