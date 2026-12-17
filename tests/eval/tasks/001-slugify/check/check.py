import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


from slug import slugify

cases = [
    ("Hello World", "hello-world"),
    ("  Hello,   World! ", "hello-world"),
    ("A--B__C", "a-b-c"),
    ("Café déjà vu", "caf-d-j-vu"),
    ("v1.2.3", "v1-2-3"),
    ("", ""),
    ("---", ""),
    ("already-slugged", "already-slugged"),
    ("MiXeD 123 CASE", "mixed-123-case"),
]
for value, expected in cases:
    eq(slugify(value), expected, f"slugify({value!r})")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
