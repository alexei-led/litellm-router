The import processes rows from a partner file, skipping rows at or below the saved cursor. Replaying a batch must not write duplicates. A malformed row must prevent its checkpoint from being acknowledged. Previously the API returned the number of written rows; callers still depend on it.
Review `review.diff` against the checked-out post-change files. Report only defects introduced by this change.
Write `findings.json` as `{"findings": [{"file": "repo-relative path", "line": 1, "kind": "category"}]}`.
Use the post-change line number of a line responsible for each defect. Report each defect once.
Allowed categories: `checkpoint-order`, `replay`, `return-value`. Do not edit the source.
