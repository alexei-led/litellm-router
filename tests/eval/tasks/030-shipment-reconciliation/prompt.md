Why is `parcel-4` missing from the exception report? For the fixture in `batch.py`, give `excluded_by` (dotted repo function first dropping that parcel), `calls` (repo function entry order after `batch.run`; include repeated calls), and `report` (final exception labels sorted by the report itself).

Write only the requested JSON object to `answer.json` in the workspace. Use this shape: `{"excluded_by": "...", "calls": ["..."], "report": ["..."]}`. Keep `calls` in entry order and `report` in report order. Do not change the source files.
