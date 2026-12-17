def report(rows):
    active = [row for row in rows if row.get("active") is not None]
    return sorted(active, key=lambda row: (row["score"], row["name"]), reverse=True)
