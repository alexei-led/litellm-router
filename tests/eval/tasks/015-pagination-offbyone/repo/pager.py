def page(items, page_number, page_size):
    start = page_number * page_size - 1
    return items[start:start + page_size]
