def memoize(fn):
    cache = {}

    def wrapper(*args, **kwargs):
        key = (repr(args), repr(sorted(kwargs.items())))
        if key not in cache:
            cache[key] = fn(*args, **kwargs)
        return cache[key]

    return wrapper
