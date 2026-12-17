import re


def match(pattern: str, path: str) -> bool:
    pieces = []
    i = 0
    while i < len(pattern):
        ch = pattern[i]
        if ch == "*":
            if i + 1 < len(pattern) and pattern[i + 1] == "*":
                pieces.append("[\s\S]*")
                i += 2
            else:
                pieces.append("[^/]*")
                i += 1
        elif ch == "?":
            pieces.append("[^/]")
            i += 1
        else:
            pieces.append(re.escape(ch))
            i += 1
    return re.fullmatch("".join(pieces), path) is not None
