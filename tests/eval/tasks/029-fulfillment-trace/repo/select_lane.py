from dispatch import LANES

def choose(order, stock):
    if stock == "partial":
        return LANES["split"]
    return LANES["priority" if order["expedite"] else "standard"]
