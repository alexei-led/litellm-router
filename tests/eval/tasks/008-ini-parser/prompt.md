Implement `parse(text)` in `iniparse.py`. It returns
`{section_name: {key: value}}`.

Apply the rules below in order, starting with the first match for each line after removing a trailing `\r`:
- A line with only whitespace is ignored.
- If the first non-whitespace character is `;` or `#`, the line is a
  comment and is ignored.
- A line with the form `[name]`, with optional whitespace around it, starts a
  section. A missing or empty name raises `ValueError`.
- A line that starts with a space or tab is a continuation of the previous
  key. Its stripped text is appended to that key's value, separated by one
  space. A continuation before any key raises `ValueError`.
- Any other line must contain `=`. A line without it raises `ValueError`.
  Everything before the first `=` is the key, everything after is the value;
  both are stripped of surrounding whitespace. An empty key raises
  `ValueError`.
- A key line before the first section raises `ValueError`.
- A duplicate key in the same section raises `ValueError`.
