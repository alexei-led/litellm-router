from transform import record
from persist import write


def ingest(rows, checkpoint, save, sink):
    for row in rows:
        if row["seq"] < checkpoint:
            continue
        save(row["seq"])
        write(sink, record(row))
    return len(rows)
