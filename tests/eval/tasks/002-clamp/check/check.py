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

from bounds import clamp

eq(clamp(5, 0, 10), 5, "inside int")
eq(clamp(-1, 0, 10), 0, "below")
eq(clamp(11, 0, 10), 10, "above")
eq(clamp(0.5, 0.0, 1.0), 0.5, "float inside")
eq(clamp(-0.25, 0.0, 1.0), 0.0, "float below")
eq(clamp(2.5, 0, 2), 2, "float value with int bounds")
raises(ValueError, lambda: clamp(5, 10, 0), "low above high")
raises(TypeError, lambda: clamp(True, 0, 1), "bool value")
raises(TypeError, lambda: clamp("5", 0, 10), "string value")
raises(TypeError, lambda: clamp(5, False, 10), "bool bound")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
