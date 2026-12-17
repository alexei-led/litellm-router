import re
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

import json

from configerr import ConfigError
from load import load

eq(load('{"a": 1, "b": [2]}'), {"a": 1, "b": [2]}, "valid input")
eq(load("null"), None, "json null")

text = '{\n  "value": [1, 2,]\n}'
try:
    json.loads(text)
except json.JSONDecodeError as decoded:
    message = decoded.msg
    coordinates = (f"line {decoded.lineno}", f"column {decoded.colno}")

try:
    load(text)
except ConfigError as exc:
    ok(isinstance(exc.__cause__, json.JSONDecodeError), "cause is JSONDecodeError")
    ok(message in str(exc), f"message must contain {message!r}")
    for coordinate in coordinates:
        ok(re.search(rf"\b{re.escape(coordinate)}\b", str(exc)), f"message must contain {coordinate!r}")
except BaseException as exc:
    fails.append(f"wrong exception type: {type(exc).__name__}")
else:
    fails.append("no error for bad json")

raises(ConfigError, lambda: load("{"), "bad object")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
