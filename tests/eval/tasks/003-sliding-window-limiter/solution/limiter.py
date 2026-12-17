from collections import deque


class SlidingWindowLimiter:
    def __init__(self, limit, window_seconds, clock):
        if limit <= 0:
            raise ValueError("limit must be positive")
        if window_seconds <= 0:
            raise ValueError("window_seconds must be positive")
        self.limit = limit
        self.window_seconds = window_seconds
        self.clock = clock
        self._accepted = deque()

    def allow(self) -> bool:
        now = self.clock()
        while self._accepted and self._accepted[0] <= now - self.window_seconds:
            self._accepted.popleft()
        if len(self._accepted) >= self.limit:
            return False
        self._accepted.append(now)
        return True

    def reset(self) -> None:
        self._accepted.clear()
