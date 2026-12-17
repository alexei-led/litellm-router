import json
import sys
from pathlib import Path


path = Path(sys.argv[1]) / "findings.json"
findings = json.loads(path.read_text())["findings"]
if not isinstance(findings, list):
    sys.exit("findings must be an array")
remaining = [('importer.py', [7], 'replay'), ('importer.py', [9, 10], 'checkpoint-order'), ('importer.py', [11], 'return-value')]
extra = 0
for finding in findings:
    file = finding["file"].strip().removeprefix("./").casefold()
    line = finding["line"]
    kind = " ".join(finding["kind"].split()).casefold()
    if type(line) is not int or line < 1:
        sys.exit("finding line must be a positive integer")
    match = next((bug for bug in remaining if file == bug[0] and line in bug[1] and kind == bug[2]), None)
    if match is None:
        extra += 1
    else:
        remaining.remove(match)
if remaining or extra > 1:
    sys.exit(f"missing {len(remaining)} defects; {extra} unmatched findings")
