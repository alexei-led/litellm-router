def clean(data):
    return [[item.strip() for item in row] for row in data]
