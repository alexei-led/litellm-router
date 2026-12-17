import re

_VERSION = re.compile(r"^([0-9]+)\.([0-9]+)\.([0-9]+)(?:-(.+))?$")


def _parse(text):
    match = _VERSION.fullmatch(text)
    if not match:
        raise ValueError(f"bad version: {text!r}")
    major, minor, patch, tag = match.groups()
    return (int(major), int(minor), int(patch)), tag


def compare(a: str, b: str) -> int:
    (a_num, a_tag), (b_num, b_tag) = _parse(a), _parse(b)
    if a_num != b_num:
        return -1 if a_num < b_num else 1
    if a_tag == b_tag:
        return 0
    if a_tag is None:
        return 1
    if b_tag is None:
        return -1
    return -1 if a_tag < b_tag else 1
