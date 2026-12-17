import copy
import json

from .defaults import DEFAULTS
from .schema import SCHEMA

_CONVERTERS = {int: int, float: float, str: str}


def _check_unknown(data, schema, where):
    if not isinstance(data, dict):
        raise ValueError(f"{where} must be an object")
    for key, value in data.items():
        if key not in schema:
            raise ValueError(f"unknown key: {key}")
        expected = schema[key]
        if isinstance(expected, dict):
            _check_unknown(value, expected, f"{where}.{key}")


def _merge(base, overlay):
    out = copy.deepcopy(base)
    for key, value in overlay.items():
        if isinstance(value, dict) and isinstance(out.get(key), dict):
            out[key] = _merge(out[key], value)
        else:
            out[key] = copy.deepcopy(value)
    return out


def _apply_env(config, key, raw, env_name):
    parts = key.lower().split("__")
    node = config
    schema = SCHEMA
    for part in parts[:-1]:
        if not isinstance(schema.get(part), dict):
            raise ValueError(f"unknown env key: {env_name}")
        node = node[part]
        schema = schema[part]
    leaf = parts[-1]
    if leaf not in schema or isinstance(schema[leaf], dict):
        raise ValueError(f"unknown env key: {env_name}")
    expected = schema[leaf]
    try:
        node[leaf] = _CONVERTERS[expected](raw)
    except (KeyError, ValueError) as exc:
        raise ValueError(f"bad value for {env_name}: {raw!r}") from exc


def _validate(data, schema, where):
    for key, expected in schema.items():
        if key not in data:
            raise ValueError(f"missing key: {where}{key}")
        value = data[key]
        if isinstance(expected, dict):
            _validate(value, expected, f"{where}{key}.")
        elif type(value) is not expected:
            raise ValueError(f"wrong type: {where}{key}")


def load(path, env):
    config = copy.deepcopy(DEFAULTS)
    if path is not None:
        with open(path, encoding="utf-8") as handle:
            data = json.load(handle)
        _check_unknown(data, SCHEMA, "config")
        config = _merge(config, data)
    for name, raw in env.items():
        if name.startswith("APP_"):
            _apply_env(config, name[4:], raw, name)
    _validate(config, SCHEMA, "")
    return config
