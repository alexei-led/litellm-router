The invoice groups amounts by currency. Each line is rounded to the nearest cent (half away from zero) before summing. Credits remain negative. Review the refactor.
Review `review.diff` against the checked-out post-change files. Report only defects introduced by this change.
Write `findings.json` as `{"findings": [{"file": "repo-relative path", "line": 1, "kind": "category"}]}`.
Use the post-change line number of a line responsible for each defect. Report each defect once.
Allowed categories: `rounding`, `sign`. Do not edit the source.
