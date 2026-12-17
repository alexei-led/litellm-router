Implement `clamp` in `bounds.py`.

`clamp(value, low, high)` returns `low` when `value` is below it, `high` when
above it, and `value` unchanged otherwise.

- Raise `ValueError` if `low` is greater than `high`.
- Raise `TypeError` if `value`, `low` or `high` is not an `int` or `float`.
  Booleans are not accepted as numbers.
