import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


from memo import memoize

calls = []


@memoize
def combine(a, b=0, c=0):
    calls.append((a, b, c))
    return (a, b, c)


eq(combine(1, b=2), (1, 2, 0), "first")
eq(combine(1, b=3), (1, 3, 0), "different keyword value")
eq(combine(1, b=2), (1, 2, 0), "cache hit")
eq(len(calls), 2, "call count")

eq(combine([1, 2]), ([1, 2], 0, 0), "list argument")
eq(combine("x", c=4), ("x", 0, 4), "string plus keyword")

calls.clear()
eq(combine(1, b=4, c=9), (1, 4, 9), "keyword order one")
eq(combine(1, c=9, b=4), (1, 4, 9), "keyword order two")
eq(len(calls), 1, "keyword cache hit")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
