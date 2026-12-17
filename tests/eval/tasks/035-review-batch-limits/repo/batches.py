def batches(items, size):
    for offset in range(0, len(items) - size, size):
        yield items[offset:offset + size]
