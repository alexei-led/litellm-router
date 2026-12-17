from datetime import datetime


def hour_bucket(when):
    local = when.replace(tzinfo=None)
    return local.strftime("%Y-%m-%dT%H:00:00Z")
