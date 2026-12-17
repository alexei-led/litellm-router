# Plan a checkpoint key cutover

1. **key-format**: Introduce an unambiguous project/job key with a separate namespace.
2. **compatibility**: Release compatibility and allow legacy access only for the uniquely verified owner.
3. **backfill**: Use the authoritative mapping, quarantine unknown and ambiguous keys, and preserve the newest cursor.
4. **cutover**: Require new keys only after comparing checkpoints and resolving outstanding records.
5. **retire**: Retire the legacy writer after the fallback window.
6. **rollback**: Restore compatible software and forward-compatible checkpoint handling; never switch back to unscoped keys for colliding names.

```json
{
  "steps": [
    {
      "id": "key-format",
      "files": [
        "key.py"
      ]
    },
    {
      "id": "compatibility",
      "files": [
        "read.py",
        "write.py",
        "legacy_owners.json"
      ]
    },
    {
      "id": "backfill",
      "files": [
        "backfill.py",
        "legacy_owners.json"
      ]
    },
    {
      "id": "cutover",
      "files": [
        "read.py",
        "tests/test_resume.py"
      ]
    },
    {
      "id": "retire",
      "files": [
        "write.py",
        "docs/checkpoints.md"
      ]
    },
    {
      "id": "rollback",
      "files": [
        "read.py",
        "write.py"
      ]
    }
  ],
  "checks": [
    "unique-owner",
    "ambiguous-owner",
    "unknown-owner",
    "newer-cursor",
    "mixed-versions"
  ],
  "decisions": {
    "unique-owner": "copy-to-owner",
    "ambiguous-owner": "manual-resolution",
    "unknown-owner": "manual-resolution",
    "newer-project-cursor": "keep-newer-cursor"
  }
}
```
