from inventory import reserve
from select_lane import choose
from audit import record
from dispatch import send

def fulfill(order):
    events = []
    stock = reserve(order["count"])
    record(events, stock)
    lane = choose(order, stock)
    dispatch = send(lane, order["zone"])
    record(events, dispatch)
    return {"status": stock, "dispatch": dispatch, "audit": events}
