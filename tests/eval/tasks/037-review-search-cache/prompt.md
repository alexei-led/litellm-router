A search can use different collections. Empty results are cacheable. Review the cache rewrite for behavioral regressions.
Review `review.diff` against the checked-out post-change files. Report only defects introduced by this change.
Write `findings.json` as `{"findings": [{"file": "repo-relative path", "line": 1, "kind": "category"}]}`.
Use the post-change line number of a line responsible for each defect. Report each defect once.
Allowed categories: `cache-hit`, `cache-key`. Do not edit the source.
