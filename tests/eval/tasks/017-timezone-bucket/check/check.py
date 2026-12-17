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

from datetime import datetime, timedelta, timezone

from bucketing import hour_bucket

eq(hour_bucket(datetime(2024, 1, 1, 1, 30, tzinfo=timezone(timedelta(hours=2)))),
   "2023-12-31T23:00:00Z", "positive offset")
eq(hour_bucket(datetime(2024, 6, 30, 23, 59, tzinfo=timezone.utc)),
   "2024-06-30T23:00:00Z", "utc")
eq(hour_bucket(datetime(2024, 3, 10, 8, 0, tzinfo=timezone(timedelta(hours=-5)))),
   "2024-03-10T13:00:00Z", "negative offset")
raises(ValueError, lambda: hour_bucket(datetime(2024, 1, 1, 1, 0)), "naive")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
