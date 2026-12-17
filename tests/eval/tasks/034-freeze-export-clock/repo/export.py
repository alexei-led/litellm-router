from manifest import write_manifest
from rows import render_row

def run(values):
    return write_manifest(values), [render_row(value) for value in values]
