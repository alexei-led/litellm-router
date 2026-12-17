Implement `sumcsv.py`.

Usage: `python sumcsv.py COLUMN FILE [FILE ...]`

For every file, read the header row and locate `COLUMN` exactly. Then sum
that column in every data row. Empty cells are an error at this stage. For
all files combined, print one JSON object on stdout:

```json
{"column": "COLUMN", "sum": 42, "rows": 3, "files": 2}
```

`rows` counts the numeric cells that were summed. `files` counts the files
read. The sum is an integer when every cell was an integer, otherwise a
float.

Errors, with a message on stderr:
- Missing argument, unreadable file, or missing column: exit code 2.
- A cell that is not a number: exit code 3.

Use the `csv` module so quoted fields work.
