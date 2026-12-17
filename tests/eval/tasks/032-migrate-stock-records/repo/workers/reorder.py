from warehouse.read import available

def reorder(rows):
    return [row["sku"] for row in rows if available(row) == 0]
