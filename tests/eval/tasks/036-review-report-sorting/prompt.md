Customers expect descending score and, for ties, ascending name. Inactive rows must remain excluded. Review the speed-up.
Review `review.diff` against the checked-out post-change files. Report only defects introduced by this change.
Write `findings.json` as `{"findings": [{"file": "repo-relative path", "line": 1, "kind": "category"}]}`.
Use the post-change line number of a line responsible for each defect. Report each defect once.
Allowed categories: `filter`, `sort`. Do not edit the source.
