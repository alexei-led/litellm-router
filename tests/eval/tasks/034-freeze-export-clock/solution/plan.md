# Plan to inject an export clock

1. **characterize**: Add coverage for standalone callers and output shape.
2. **accept-timestamp**: Add optional UTC timestamp parameters and retain existing standalone defaults.
3. **wire-batch**: Read the injected clock once at the batch entry and pass its value to manifest and rows.
4. **verify**: Use a stepping clock across midnight and a fixed clock on repeat runs; document the shared timestamp.
5. **rollback**: Revert entry-point wiring without changing standalone parameters or output shape.

```json
{
  "steps": [
    {
      "id": "characterize",
      "files": [
        "one_row.py",
        "monitor.py",
        "tests/test_export.py"
      ]
    },
    {
      "id": "accept-timestamp",
      "files": [
        "manifest.py",
        "rows.py"
      ]
    },
    {
      "id": "wire-batch",
      "files": [
        "export.py",
        "manifest.py",
        "rows.py"
      ]
    },
    {
      "id": "verify",
      "files": [
        "tests/test_export.py",
        "docs/export.md"
      ]
    },
    {
      "id": "rollback",
      "files": [
        "export.py"
      ]
    }
  ],
  "checks": [
    "standalone-calls",
    "midnight-boundary",
    "fixed-clock-rerun"
  ],
  "decisions": {
    "batch-clock": "one-reading-at-entry",
    "standalone-caller": "keep-existing-call",
    "midnight-boundary": "all-use-entry-time"
  }
}
```
