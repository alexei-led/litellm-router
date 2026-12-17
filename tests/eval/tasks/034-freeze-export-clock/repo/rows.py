from datetime import datetime, timezone

def render_row(value):
    return {"timestamp": datetime.now(timezone.utc).isoformat(), "value": value}
