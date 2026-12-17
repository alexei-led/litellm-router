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
expected = {'total': '675', 'price_source': 'pricing.py:price_for', 'default_total': '690'}
if normalize(actual) != normalize(expected):
    sys.exit("answer.json does not match the repository behavior")
