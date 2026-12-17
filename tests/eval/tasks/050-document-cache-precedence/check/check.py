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
expected = [("flag", "--cache-home"), ("environment", "work_cache_home"), ("default", ".work-cache")]
rows = []
for line in text.casefold().replace("`", "").splitlines():
    cells = tuple(part.strip() for part in line.strip().strip("|").split("|"))
    if len(cells) == 2 and cells[0] in {"flag", "environment", "default"}:
        rows.append(cells)
eq(rows, expected, "precedence table")
lines = [line for block in re.findall(r"^```(?:sh|shell|bash)\s*\n([^`]+)```", text, re.M | re.I)
         for line in block.splitlines() if line.strip()]
cmds = [shlex.split(line) for line in lines]
flag = any(len(cmd) >= 3 and cmd[0].startswith("python") and cmd[1].removeprefix("./") == "cli.py"
           and cmd[2:] in [["--cache-home", "./cache-test"], ["--cache-home=./cache-test"]] for cmd in cmds)
env = any(len(cmd) == 3 and cmd[0] == "WORK_CACHE_HOME=./cache-test" and cmd[1].startswith("python")
          and cmd[2].removeprefix("./") == "cli.py" for cmd in cmds)
ok(flag and env, "flag and env examples")
ok("CACHE_DIR" not in text, "obsolete env name gone")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
