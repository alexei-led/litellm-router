"""Sample serving-loop wakeup delay against absolute deadlines."""

import asyncio
import time
from collections import deque
from contextlib import contextmanager

PERIOD_S = 0.02


class LoopLag:
    def __init__(self):
        self.rows = deque(maxlen=16384)
        self.drops = 0
        self.loop_type = None

    @contextmanager
    def active(self):
        loop = asyncio.get_running_loop()
        self.loop_type = type(loop).__name__

        def sample(deadline):
            nonlocal timer
            delay = max(0.0, loop.time() - deadline)
            missed = int(delay / PERIOD_S)
            if len(self.rows) == self.rows.maxlen:
                self.drops += 1
            self.rows.append((time.time_ns(), round(delay * 1e9), missed))
            deadline += (missed + 1) * PERIOD_S
            timer = loop.call_at(deadline, sample, deadline)

        deadline = loop.time() + PERIOD_S
        timer = loop.call_at(deadline, sample, deadline)
        try:
            yield
        finally:
            timer.cancel()

    def snapshot(self, samples):
        return {
            "loop": self.loop_type,
            "lag_drops": self.drops,
            "lag": list(self.rows) if samples else [],
        }
