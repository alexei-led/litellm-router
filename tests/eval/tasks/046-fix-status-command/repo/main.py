import sys

if sys.argv[1:] != ["status"]:
    raise SystemExit("usage: main.py status")
print("ready")
