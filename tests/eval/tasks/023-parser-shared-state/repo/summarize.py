def summarize(lines, acc={}):
    for line in lines:
        if not line.strip():
            continue
        key, sep, value = line.partition("=")
        if not sep:
            raise ValueError(f"missing '=': {line!r}")
        acc[key.strip()] = value.strip()
    return acc
