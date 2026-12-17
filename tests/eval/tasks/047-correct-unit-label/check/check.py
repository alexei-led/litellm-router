import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def ok(cond, label):
    if not cond:
        fails.append(label)


text = (ws / "README.md").read_text()
rows = [[cell.strip().strip("`").casefold() for cell in line.strip().strip("|").split("|")]
        for line in text.splitlines() if line.strip().startswith("|")]
vals = [row[1:] for row in rows if row[0] == "timeout"]
ok(len(vals) == 1 and vals[0][0].replace(",", "") == "2500" and vals[0][1] in {"ms", "millisecond", "milliseconds"}, "correct timeout row")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
