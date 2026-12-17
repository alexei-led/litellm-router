The test in `test_bucketing.py` fails. `hour_bucket` must return the UTC hour
that contains the given aware datetime, formatted `YYYY-MM-DDTHH:00:00Z`.
Raise `ValueError` for a naive datetime. Fix the function; do not change the
test.
