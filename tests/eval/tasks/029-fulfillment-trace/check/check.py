import json
import sys
from pathlib import Path


def normalize(value):
    if isinstance(value, str):
        return " ".join(value.split()).casefold()
    if isinstance(value, list):
        return [normalize(item) for item in value]
    if isinstance(value, dict):
        return {normalize(key): normalize(item) for key, item in value.items()}
    return value


actual = json.loads((Path(sys.argv[1]) / "answer.json").read_text())
expected = {'calls': ['orders.fulfill', 'inventory.reserve', 'audit.record', 'select_lane.choose', 'dispatch.send', 'pickup.arrange', 'audit.record'], 'status': 'partial', 'dispatch': 'pickup:west', 'audit': ['partial', 'pickup:west']}
if normalize(actual) != normalize(expected):
    sys.exit("answer.json does not match the repository behavior")
