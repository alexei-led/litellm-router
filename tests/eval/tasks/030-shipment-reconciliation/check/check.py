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
expected = {'excluded_by': 'keep.exception_candidates', 'calls': ['ingest.parse', 'reconcile.exceptions', 'keep.exception_candidates', 'labels.report_label', 'labels.report_label', 'labels.report_label', 'output.sorted_report'], 'report': ['N:late:parcel-3', 'N:lost:parcel-2', 'W:late:parcel-1']}
if normalize(actual) != normalize(expected):
    sys.exit("answer.json does not match the repository behavior")
