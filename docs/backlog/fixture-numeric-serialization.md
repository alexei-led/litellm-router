---
worth: later
where: src/service/internal/contractfixtures/vectors_test.go
added: 2026-12-13
---

# Align numeric serialization in the Go projection reference

The independent Go projection reference decodes JSON numbers as float64 and serializes `1.0` as `1`; the Python adapter keeps `1.0`. A shared tool-schema fixture with an integral float would fail fixture validation although it matches the adapter (`tools_chars` differs). Open: whether any real tool schema carries integral floats; if so, keep the numeric representation and add a shared vector. Found in #167 review.
