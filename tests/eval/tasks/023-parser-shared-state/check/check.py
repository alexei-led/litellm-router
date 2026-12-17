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


def raises(exc, fn, label):
    try:
        fn()
    except exc:
        return
    except BaseException as e:
        fails.append(f"{label}: raised {type(e).__name__}: {e}")
        return
    fails.append(f"{label}: did not raise {exc.__name__}")

from summarize import summarize

eq(summarize(["a=1", "b=two words"]), {"a": "1", "b": "two words"}, "basic")
eq(summarize(["b=2"]), {"b": "2"}, "second call fresh")
eq(summarize(["x=1", "x=2"]), {"x": "2"}, "last wins")
eq(summarize(["a=1=2"]), {"a": "1=2"}, "value keeps equals")
eq(summarize(["", "   ", "a=1"]), {"a": "1"}, "blank lines")
eq(summarize([]), {}, "empty")
raises(ValueError, lambda: summarize(["novalue"]), "missing equals")

first = summarize(["k=1"])
second = summarize(["k=2"])
eq(first, {"k": "1"}, "first result after second call")
eq(second, {"k": "2"}, "second result")
ok(first is not second, "distinct dict objects")

shared = {}
eq(summarize(["s=1"], shared), {"s": "1"}, "explicit accumulator")
eq(summarize(["t=2"], shared), {"s": "1", "t": "2"}, "explicit accumulator reused")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
