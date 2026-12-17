import json


def run(path):
    try:
        with open(path, encoding="utf-8") as handle:
            result = json.load(handle)
    except FileNotFoundError:
        return 4
    except json.JSONDecodeError:
        return 2
    return 0 if isinstance(result, dict) else 2
