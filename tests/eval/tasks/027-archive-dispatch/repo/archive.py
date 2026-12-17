from readers import READERS
from prepare import clean
from persist import write_rows

def run_import(kind, rows, preview):
    data = clean(READERS[kind](rows))
    if preview:
        return "preview complete"
    return write_rows(data)
