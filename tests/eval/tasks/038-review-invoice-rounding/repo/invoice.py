from decimal import Decimal, ROUND_HALF_UP


def total(lines):
    out = {}
    for currency, amount in lines:
        out[currency] = out.get(currency, Decimal(0)) + abs(Decimal(amount))
    return {key: value.quantize(Decimal("0.01"), rounding=ROUND_HALF_UP) for key, value in out.items()}
