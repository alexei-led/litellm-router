import json


def load(text):
    try:
        return json.loads(text)
    except Exception:
        raise ValueError("invalid config")
