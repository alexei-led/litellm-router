from overrides import ACCEPTED_LOST
from states import EXCEPTION_STATES

def exception_candidates(rows):
    return [row for row in rows if row["state"] in EXCEPTION_STATES and row["id"] not in ACCEPTED_LOST]
