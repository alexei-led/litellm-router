import csv
import json
import sys


def read_rows(path):
    with open(path, newline="", encoding="utf-8") as handle:
        reader = csv.reader(handle)
        try:
            header = next(reader)
        except StopIteration:
            raise ValueError("empty file")
        if len(set(header)) != len(header):
            raise ValueError("duplicate header")
        return header, [row for row in reader]


def sum_column(rows, column):
    header, data = rows
    try:
        index = header.index(column)
    except ValueError:
        raise KeyError(column)
    total = 0
    count = 0
    for row in data:
        if index >= len(row) or row[index] == "":
            continue
        cell = row[index]
        try:
            total += int(cell)
        except ValueError:
            try:
                total += float(cell)
            except ValueError:
                raise ValueError(cell)
        count += 1
    return total, count


def main(argv):
    if len(argv) < 2:
        print("usage: sumcsv.py COLUMN FILE [FILE ...]", file=sys.stderr)
        return 2
    column, paths = argv[0], argv[1:]
    total = 0
    rows = 0
    for path in paths:
        try:
            parsed = read_rows(path)
        except (OSError, ValueError) as exc:
            print(f"cannot read {path}: {exc}", file=sys.stderr)
            return 2
        try:
            subtotal, count = sum_column(parsed, column)
        except KeyError:
            print(f"missing column: {column}", file=sys.stderr)
            return 2
        except ValueError as exc:
            print(f"bad number: {exc}", file=sys.stderr)
            return 3
        total += subtotal
        rows += count
    print(json.dumps({"column": column, "sum": total, "rows": rows, "files": len(paths)}))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
