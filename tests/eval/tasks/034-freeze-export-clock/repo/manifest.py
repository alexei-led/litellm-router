from datetime import datetime, timezone

def write_manifest(rows):
    return {"timestamp": datetime.now(timezone.utc).isoformat(), "rows": len(rows)}
