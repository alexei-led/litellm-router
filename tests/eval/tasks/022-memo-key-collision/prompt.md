`memoize` in `memo.py` caches by positional arguments only, so calls that
differ only in keyword arguments return a stale result. The test in
`test_memo.py` fails.

Fix `memoize` so that:
- calls with different keyword arguments are cached separately;
- calls with the same arguments hit the cache regardless of keyword order;
- argument values of any type that `repr` can handle keep working.
