def parse(text: str) -> dict:
    result = {}
    section = None
    last_key = None
    for raw in text.split("\n"):
        line = raw[:-1] if raw.endswith("\r") else raw
        if not line.strip():
            continue
        stripped = line.strip()
        if stripped[0] in ";#":
            continue
        if stripped.startswith("[") and stripped.endswith("]"):
            name = stripped[1:-1].strip()
            if not name:
                raise ValueError("empty section name")
            section = name
            result.setdefault(section, {})
            last_key = None
            continue
        if line[0] in " \t":
            if last_key is None or section is None:
                raise ValueError("continuation before a key")
            result[section][last_key] += " " + stripped
            continue
        if "=" not in line:
            raise ValueError(f"missing '=': {line!r}")
        key, value = line.split("=", 1)
        key = key.strip()
        value = value.strip()
        if not key:
            raise ValueError("empty key")
        if section is None:
            raise ValueError("key before any section")
        if key in result[section]:
            raise ValueError(f"duplicate key: {key}")
        result[section][key] = value
        last_key = key
    return result
