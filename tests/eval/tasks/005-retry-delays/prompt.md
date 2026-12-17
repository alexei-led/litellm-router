Implement `delays` in `retry.py`.

`delays(attempts, base=0.5, cap=30.0)` returns a list of `attempts` delays.
Delay `i`, counted from zero, is `base * 2 ** i`, but never more than `cap`.
Return an empty list for zero attempts. Raise `ValueError` if `attempts` is
negative or `base` or `cap` is not positive.
