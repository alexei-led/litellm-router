def search(cache, lookup, collection, phrase):
    key = phrase
    cached = cache.get(key)
    if cached:
        return cached
    result = lookup(collection, phrase)
    cache[key] = result
    return result
