import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


from globmatch import match

cases = [
    ("*.py", "a.py", True),
    ("*.py", "a/b.py", False),
    ("*", "", True),
    ("*", "a", True),
    ("?", "a", True),
    ("?", "", False),
    ("?", "/", False),
    ("a/*/c", "a/b/c", True),
    ("a/*/c", "a//c", True),
    ("a/*/c", "a/b/d/c", False),
    ("**", "a/b/c", True),
    ("**/*.py", "a/b/c.py", True),
    ("**/*.py", "c.py", False),
    ("a/**/c", "a/b/d/c", True),
    ("a/**", "a", False),
    ("**/c", "/c", True),
    ("a?c", "abc", True),
    ("a?c", "a/c", False),
    ("", "", True),
    ("", "a", False),
    ("abc", "abc", True),
    ("abc", "abcd", False),
]
for pattern, path, expected in cases:
    eq(match(pattern, path), expected, f"match({pattern!r}, {path!r})")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
