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
import json
import tempfile
from pathlib import Path

from appconfig.defaults import DEFAULTS
from appconfig.loader import load

before = copy.deepcopy(DEFAULTS)
eq(load(None, {}), DEFAULTS, "defaults only")
eq(DEFAULTS, before, "defaults not mutated")

with tempfile.TemporaryDirectory() as td:
    path = Path(td) / "c.json"
    path.write_text(json.dumps({"db": {"port": 6000}, "timeout": 45}), encoding="utf-8")
    eq(load(str(path), {}), {"db": {"host": "localhost", "port": 6000}, "timeout": 45}, "file over defaults")

    path.write_text(json.dumps({"db": {"port": 6000}, "timeout": 45}), encoding="utf-8")
    out = load(str(path), {"APP_DB__PORT": "7000", "APP_TIMEOUT": "60", "OTHER": "x"})
    eq(out, {"db": {"host": "localhost", "port": 7000}, "timeout": 60}, "env over file")

    eq(load(None, {"APP_DB__HOST": "db.local"})["db"]["host"], "db.local", "env alone")
    eq(DEFAULTS, before, "defaults unchanged after nested overrides")
    eq(load(None, {}), before, "loading again starts with the original defaults")

    path.write_text(json.dumps({"db": {"port": 6000}, "nope": 1}), encoding="utf-8")
    raises(ValueError, lambda: load(str(path), {}), "unknown file key")

raises(ValueError, lambda: load(None, {"APP_NOPE": "1"}), "unknown env key")
raises(ValueError, lambda: load(None, {"APP_TIMEOUT__VALUE": "1"}), "nested path through a scalar")
with tempfile.TemporaryDirectory() as td:
    path = Path(td) / "bad.json"
    for text in ['{"db": {"port": true}}', '{"db": []}', '{"db": {"extra": 1}}', '[]']:
        path.write_text(text)
        raises(ValueError, lambda: load(path, {}), "invalid file shape")
raises(ValueError, lambda: load(None, {"APP_DB__PORT": "abc"}), "bad int")
raises(ValueError, lambda: load(None, {"APP_TIMEOUT": "1.5"}), "float for int")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
