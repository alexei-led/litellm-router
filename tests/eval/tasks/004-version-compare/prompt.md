Implement `compare` in `versioncmp.py`.

A version is `MAJOR.MINOR.PATCH` followed by an optional `-TAG`. The three
numeric parts are compared as integers. A version with a tag is lower than
the same version without one. Two tags compare by plain string ordering
(Python's `<`). Return `-1`, `0` or `1`.

Raise `ValueError` when a version does not match the shape: three dot-separated
non-empty ASCII digit groups, optionally `-` and one or more characters
other than a newline.
