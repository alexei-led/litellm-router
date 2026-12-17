def csv_rows(rows):
    return [line.split(",") for line in rows]

def text_rows(rows):
    return [[line] for line in rows]

READERS = {"csv": csv_rows, "txt": text_rows}
