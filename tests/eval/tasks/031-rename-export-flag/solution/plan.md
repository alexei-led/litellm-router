# Plan an export flag rename

1. **compatible**: Accept both spellings in the same destination and test both.
2. **migrate**: Switch jobs and examples after the compatible release.
3. **remove**: After the compatibility release, remove the old spelling and test rejection.
4. **rollback**: Restore the parser that accepts both spellings, without rolling back migrated jobs.

```json
{
  "steps": [
    {
      "id": "compatible",
      "files": [
        "cli.py",
        "tests/test_export.py"
      ]
    },
    {
      "id": "migrate",
      "files": [
        "daily.sh",
        "README.md"
      ]
    },
    {
      "id": "remove",
      "files": [
        "cli.py",
        "tests/test_export.py"
      ]
    },
    {
      "id": "rollback",
      "files": [
        "cli.py"
      ]
    }
  ],
  "checks": [
    "legacy-flag",
    "new-flag",
    "scheduled-job"
  ],
  "decisions": {
    "compatible-parser": "accept-both",
    "removal-gate": "after-compatibility-release",
    "remove-rollback": "restore-both"
  }
}
```
