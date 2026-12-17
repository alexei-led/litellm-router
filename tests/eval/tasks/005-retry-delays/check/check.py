import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


def raises(exc, fn, label):
    try:
        fn()
    except exc:
        return
    except BaseException as e:
        fails.append(f"{label}: raised {type(e).__name__}: {e}")
        return
    fails.append(f"{label}: did not raise {exc.__name__}")

from retry import delays

eq(delays(0), [], "zero attempts")
eq(delays(8), [0.5, 1.0, 2.0, 4.0, 8.0, 16.0, 30.0, 30.0], "default cap")
eq(delays(5, base=10, cap=25), [10, 20, 25, 25, 25], "cap")
eq(delays(3, base=1, cap=100), [1, 2, 4], "custom base")
raises(ValueError, lambda: delays(-1), "negative attempts")
raises(ValueError, lambda: delays(2, base=0), "zero base")
raises(ValueError, lambda: delays(2, cap=-1), "negative cap")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
