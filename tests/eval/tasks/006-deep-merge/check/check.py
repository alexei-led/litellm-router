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

import copy
from deepmerge import merge, merge_all

base = {"db": {"host": "h", "port": 1}, "flags": [1, 2], "keep": {"base": {"v": 1}}, "gone": 1}
overlay = {"db": {"port": 2}, "flags": [3], "new": {"overlay": {"v": 2}}, "gone": None}
snapshot_base = copy.deepcopy(base)
snapshot_overlay = copy.deepcopy(overlay)
out = merge(base, overlay)
eq(out, {
    "db": {"host": "h", "port": 2},
    "flags": [3],
    "keep": {"base": {"v": 1}},
    "new": {"overlay": {"v": 2}},
    "gone": None,
}, "merged")
eq(base, snapshot_base, "base not mutated")
eq(overlay, snapshot_overlay, "overlay not mutated")
out["db"]["host"] = "changed"
out["keep"]["base"]["v"] = 3
out["new"]["overlay"]["v"] = 4
eq(base, snapshot_base, "base unchanged after result edits")
eq(overlay, snapshot_overlay, "overlay unchanged after result edits")
raises(TypeError, lambda: merge([], {}), "list base")
raises(TypeError, lambda: merge({}, "x"), "string overlay")

eq(merge_all([]), {}, "merge_all empty")
eq(merge_all([{"a": {"b": 1}}, {"a": {"c": 2}}]), {"a": {"b": 1, "c": 2}}, "merge_all nested")

raises(TypeError, lambda: merge_all([{}, []]), "invalid configuration")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
