`batches` must emit every item once in order, including a final partial batch or an exactly full last batch.
Review `review.diff` against the checked-out post-change files. Report only defects introduced by this change.
Write `findings.json` as `{"findings": [{"file": "repo-relative path", "line": 1, "kind": "category"}]}`.
Use the post-change line number of a line responsible for each defect. Report each defect once.
Allowed categories: `boundary`. Do not edit the source.
