import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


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

from limiter import SlidingWindowLimiter

now = [0.0]


def clock():
    return now[0]


raises(ValueError, lambda: SlidingWindowLimiter(0, 10, clock), "zero limit")
raises(ValueError, lambda: SlidingWindowLimiter(2, 0, clock), "zero window")

lim = SlidingWindowLimiter(2, 10, clock)
ok(lim.allow(), "first accepted")
now[0] = 1.0
ok(lim.allow(), "second accepted")
now[0] = 2.0
ok(not lim.allow(), "third rejected")
now[0] = 10.0
ok(lim.allow(), "window is half-open at the boundary")
now[0] = 10.5
ok(not lim.allow(), "still two accepted in window")
now[0] = 11.5
ok(lim.allow(), "oldest left the window")

now[0] = 100.0
lim2 = SlidingWindowLimiter(1, 5, clock)
ok(lim2.allow(), "reset fixture first")
ok(not lim2.allow(), "reset fixture second")
lim2.reset()
ok(lim2.allow(), "allow after reset")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
