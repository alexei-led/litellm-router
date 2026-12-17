Implement `merge` in `deepmerge.py`.

`merge(base, overlay)` returns a new dictionary. Nested dictionaries are
merged recursively. For every other value, including lists, the overlay value
replaces the base value. Keys only in `base` stay. Neither input may be
mutated. Changing a returned nested dictionary must not change either input. Raise `TypeError` if either argument is not a dict.
