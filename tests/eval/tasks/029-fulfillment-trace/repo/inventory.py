from limits import AVAILABLE

def reserve(count):
    return "partial" if count > AVAILABLE else "ready"
