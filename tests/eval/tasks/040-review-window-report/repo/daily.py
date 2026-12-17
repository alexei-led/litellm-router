from datetime import datetime


def summarize(events, start, end):
    seen = {}
    for event in events:
        ts = datetime.fromisoformat(event["when"])
        if not start <= ts <= end:
            continue
        day = ts.date().isoformat()
        seen.setdefault(day, set()).add(event["name"])
    return {day: len(names) for day, names in seen.items()}
