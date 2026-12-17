import copy


def merge(base, overlay):
    if not isinstance(base, dict) or not isinstance(overlay, dict):
        raise TypeError("merge takes two dicts")
    out = copy.deepcopy(base)
    for key, value in overlay.items():
        if isinstance(value, dict) and isinstance(out.get(key), dict):
            out[key] = merge(out[key], value)
        else:
            out[key] = copy.deepcopy(value)
    return out


def merge_all(configs):
    out = {}
    for item in configs:
        out = merge(out, item)
    return out
