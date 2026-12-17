"""Synthetic fixtures only: no provider defaults or real prices."""

from prefix_replay import Prices, Replay, Route

ROUTE = Route("scope-a", "toy", "model-a", "deploy-a", "high")
PREFIX = "synthetic stable block"
PRICES = Prices(
    short=10, long=40, short_write=6, long_write=13, read=1, allow_refresh=True
)
# Tick, measured prefix read tokens. A missing counter is not a zero.
TRACE = ((0, None), (1, 0), (13, 0), (21, 100), (33, 0))


def main():
    replay = Replay({"toy": PRICES}, count=1, spend=100, idle=15)
    for at, reads in TRACE:
        forecast = replay.observe(
            at, ROUTE, PREFIX, tokens=100, read_tokens=reads, ttl=10
        )
        print(at, forecast if forecast else "unknown")
        if at == 21:
            print(30, "refresh reservation:", replay.refresh(30, ROUTE, PREFIX))
    print("remaining count/spend:", replay.count_left, replay.spend_left)


if __name__ == "__main__":
    main()
