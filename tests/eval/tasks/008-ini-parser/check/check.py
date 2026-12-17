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

from iniparse import parse

text = """# top comment

[ server ]
host = example
port = 8080

; another comment
banner = hello
   world
   again

[empty]
key =
"""
eq(parse(text), {
    "server": {"host": "example", "port": "8080", "banner": "hello world again"},
    "empty": {"key": ""},
}, "full document")
eq(parse(""), {}, "empty document")
eq(parse("[a]\r\nk = v\r\n"), {"a": {"k": "v"}}, "CRLF")

raises(ValueError, lambda: parse("k = v"), "key before section")
raises(ValueError, lambda: parse("[]"), "empty section")
raises(ValueError, lambda: parse("[a]\nnovalue"), "missing equals")
raises(ValueError, lambda: parse("[a]\n= v"), "empty key")
raises(ValueError, lambda: parse("[a]\nk = 1\nk = 2"), "duplicate key")
raises(ValueError, lambda: parse("  indented"), "continuation first")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
