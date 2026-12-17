from pricing import price_for
from settings import markdown

def purchase(sku, qty, env):
    return {"sku": sku, "total": (price_for(sku) - markdown(env)) * qty}
