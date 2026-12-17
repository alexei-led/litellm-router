from collections import deque


class SlidingWindowLimiter:
    def __init__(self, limit, window_seconds, clock):
        self.limit = limit
        self.window_seconds = window_seconds
        self.clock = clock

    def allow(self) -> bool:
        raise NotImplementedError("allow is not implemented")
