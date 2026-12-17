Implement `load(path, env)` in `appconfig/loader.py`.

Start from a deep copy of `DEFAULTS`. If `path` is not None, read that JSON
file as an object and merge it over the defaults: dicts merge recursively,
every other value replaces. Then apply `env`, a mapping of environment
variables.

Environment keys are `APP_<KEY>` for a top-level key or `APP_<SECTION>__<KEY>` for a nested key
(two underscores separate levels). Lowercase the rest before using it. The value is converted with the
type in `SCHEMA`: `int` parses an integer, `float` parses a float, `str` stays
as is. A value for a key that is not in `SCHEMA`, or a value that does not
parse, raises `ValueError`. Unknown keys in the JSON file also raise
`ValueError`.

Finally check that every key in `SCHEMA` is present and has the exact type
(the value may not be a bool where an int is required). Return the resulting
dict. Do not mutate `DEFAULTS`.
