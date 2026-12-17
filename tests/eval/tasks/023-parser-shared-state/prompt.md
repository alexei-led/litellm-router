`summarize` in `summarize.py` turns `key=value` lines into a dict. The test
`test_calls_are_independent` fails: a later call sees keys from an earlier
one.

Requirements for the fix:
- calls without an accumulator return a fresh dict;
- an explicit accumulator keeps the existing update-in-place behaviour;
- the last value wins for a repeated key;
- blank lines are ignored;
- a non-blank line without `=` raises `ValueError`;
- the other tests in `test_summarize.py` keep passing.
