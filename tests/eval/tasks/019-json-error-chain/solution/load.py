import json

from configerr import ConfigError


def load(text):
    try:
        return json.loads(text)
    except json.JSONDecodeError as exc:
        raise ConfigError(f"invalid config: {exc}") from exc
