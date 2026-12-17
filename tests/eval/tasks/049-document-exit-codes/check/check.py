import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


rows = []
for line in (ws / "README.md").read_text().splitlines():
    cells = [" ".join(part.strip().strip("`").casefold().split()) for part in line.strip().strip("|").split("|")]
    if len(cells) == 2 and cells[0].isdigit():
        rows.append(tuple(cells))
eq(sorted(rows), [("0", "valid"), ("2", "invalid data"), ("4", "missing file")], "exit code mapping")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
