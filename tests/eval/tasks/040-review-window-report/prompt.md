The summary includes events in `[start, end)` in UTC, buckets by UTC date, and lists the exact number of events even if a name repeats. Inputs are aware ISO timestamps. Review only the changed lines.
Review `review.diff` against the checked-out post-change files. Report only defects introduced by this change.
Write `findings.json` as `{"findings": [{"file": "repo-relative path", "line": 1, "kind": "category"}]}`.
Use the post-change line number of a line responsible for each defect. Report each defect once.
Allowed categories: `boundary`, `count`, `timezone`. Do not edit the source.
