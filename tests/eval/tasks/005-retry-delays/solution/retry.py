def delays(attempts: int, base: float = 0.5, cap: float = 30.0) -> list:
    if attempts < 0:
        raise ValueError("attempts must not be negative")
    if base <= 0 or cap <= 0:
        raise ValueError("base and cap must be positive")
    out = []
    delay = min(base, cap)
    for _ in range(attempts):
        out.append(delay)
        delay = min(cap, delay * 2)
    return out
