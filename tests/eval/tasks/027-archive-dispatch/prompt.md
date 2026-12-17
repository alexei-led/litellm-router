For a successful CSV import with `preview=False`, list `calls`: dotted function names in execution order, starting after `cli.run` is entered. Include only calls defined in this repo; include calls inside calls. In `preview_result`, give the exact return string when `preview=True` with the same input.

Write only the requested JSON object to `answer.json` in the workspace. Use this shape: `{"calls": ["..."], "preview_result": "..."}`. The calls array is in execution order. Do not change the source files.
