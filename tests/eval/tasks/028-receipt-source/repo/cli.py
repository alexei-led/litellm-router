from checkout import purchase
from receipts import render

def preview(sku, qty, env):
    return render(purchase(sku, qty, env))
