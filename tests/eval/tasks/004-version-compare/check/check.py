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

from versioncmp import compare

eq(compare("1.2.3", "1.2.4"), -1, "patch")
eq(compare("1.3.0", "1.2.9"), 1, "minor")
eq(compare("2.0.0", "10.0.0"), -1, "numeric not lexical")
eq(compare("1.0.0", "1.0.0"), 0, "equal")
eq(compare("1.0.0-alpha", "1.0.0"), -1, "tag lower")
eq(compare("1.0.0", "1.0.0-alpha"), 1, "untagged higher")
eq(compare("1.0.0-alpha", "1.0.0-beta"), -1, "tag ordering")
eq(compare("1.0.0-rc.10", "1.0.0-rc.9"), -1, "tag text ordering")
for bad in ["1.2", "1.2.x", "1..2", "1.2.3-", "v1.2.3", ""]:
    raises(ValueError, lambda v=bad: compare(v, "1.0.0"), f"invalid {bad!r}")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
