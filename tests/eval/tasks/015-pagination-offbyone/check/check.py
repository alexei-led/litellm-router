import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


from pager import page

items = ["a", "b", "c", "d", "e", "f", "g"]
eq(page(items, 1, 3), ["a", "b", "c"], "first page")
eq(page(items, 2, 3), ["d", "e", "f"], "second page")
eq(page(items, 3, 3), ["g"], "partial last page")
eq(page(items, 4, 3), [], "past the end")
eq(page(items, 1, 1), ["a"], "page size one")
eq(page([], 1, 5), [], "empty input")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
