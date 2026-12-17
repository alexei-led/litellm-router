from datetime import timezone


def hour_bucket(when):
    if when.tzinfo is None or when.utcoffset() is None:
        raise ValueError("an aware datetime is required")
    return when.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:00:00Z")
