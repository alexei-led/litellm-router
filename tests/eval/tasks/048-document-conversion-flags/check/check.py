import re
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


def unmark(value):
    return value.strip(" `*_\"'“”‘’\t")


text = (ws / "README.md").read_text().casefold()
rows = {}
for line in text.splitlines():
    cells = re.split(r"(?<!\\)\|", line.strip())
    if len(cells) == 1:
        continue
    if cells[0] == "":
        cells = cells[1:]
    if cells and cells[-1] == "":
        cells = cells[:-1]
    if not cells or not re.fullmatch(r"--[a-z][a-z-]*", flag := unmark(cells[0])):
        continue
    if len(cells) != 3:
        fails.append(f"{flag}: expected exactly three table cells")
        continue
    ok(flag not in rows, "each flag documented once")
    choices = re.split(r"[,/]|\\\||\bor\b|\band\b", cells[2])
    rows[flag] = (unmark(cells[1]), {unmark(value) for value in choices if value.strip()})
eq(rows, {"--format": ("json", {"plain", "json"}), "--case": ("lower", {"upper", "lower"})}, "options")
ok("--pretty" not in text, "obsolete flag removed")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
