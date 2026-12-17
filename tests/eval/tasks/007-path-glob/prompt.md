Implement `match(pattern, path)` in `globmatch.py`.

- `*` matches zero or more characters other than `/`.
- `**` matches zero or more characters including `/`.
- `?` matches exactly one character other than `/`.
- Every other character matches itself. There are no character classes and
  no escape sequences.
- The whole `path` must match the whole `pattern`. Both arguments are plain
  strings.
