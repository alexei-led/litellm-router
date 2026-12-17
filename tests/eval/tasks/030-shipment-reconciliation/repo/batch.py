from ingest import parse
from reconcile import exceptions

FIXTURE = ["parcel-1,west,late", "parcel-2,north,lost", "parcel-3,north,late", "parcel-4,west,lost"]

def run():
    return exceptions(parse(FIXTURE))
