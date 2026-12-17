import sys
from pathlib import Path

ws = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(ws))

fails = []


def eq(actual, expected, label):
    if actual != expected:
        fails.append(f"{label}: expected {expected!r}, got {actual!r}")


from search_index import build_index, search

docs = {
    "a": "The quick brown fox jumps.",
    "b": "A quick, brown dog.",
    "c": "Brown quick fox.",
    "d": "quick quick brown",
    "e": "nothing here",
}
index = build_index(docs)
eq(search(index, "quick brown"), ["a", "b", "d"], "adjacent")
eq(search(index, "brown quick"), ["c"], "order matters")
eq(search(index, "quick"), ["a", "b", "c", "d"], "single token")
eq(search(index, "quick fox"), ["c"], "skip non-adjacent occurrences")
eq(search(index, "quick quick"), ["d"], "repeated token")
eq(search(index, "quick brown fox"), ["a"], "three tokens")
eq(search(index, ""), [], "empty phrase")
eq(search(index, "!!! ???"), [], "punctuation-only phrase")
eq(search(index, "QUICK BROWN"), ["a", "b", "d"], "case insensitive")

index2 = build_index({"x": "alpha; beta, gamma", "y": "alpha gamma beta"})
eq(search(index2, "alpha beta"), ["x"], "punctuation does not break adjacency")
eq(search(index2, "beta gamma"), ["x"], "second pair")

if fails:
    print("FAIL")
    for f in fails:
        print(" -", f)
    sys.exit(1)
print("ok")
