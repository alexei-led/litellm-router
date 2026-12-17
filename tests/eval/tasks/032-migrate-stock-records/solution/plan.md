# Plan the stock record migration

1. **expand**: Allow both forms and dual-write qty as on_hand minus reserved.
2. **backfill**: Set on_hand to qty and reserved to zero for old records; make backfill resumable and verify counts.
3. **switch-reader**: Switch readers once both representations agree; retain legacy fallback during the window.
4. **retire-legacy**: Only after legacy readers are gone, stop requiring or emitting qty.
5. **rollback**: Before retiring qty, switch readers back; after retirement, restore dual-write and rebuild qty before rolling readers back.

```json
{
  "steps": [
    {
      "id": "expand",
      "files": [
        "schema/stock.json",
        "warehouse/write.py"
      ]
    },
    {
      "id": "backfill",
      "files": [
        "scripts/snapshot.py",
        "tests/test_snapshot.py"
      ]
    },
    {
      "id": "switch-reader",
      "files": [
        "warehouse/read.py",
        "workers/reorder.py"
      ]
    },
    {
      "id": "retire-legacy",
      "files": [
        "warehouse/write.py",
        "schema/stock.json",
        "docs/export.md"
      ]
    },
    {
      "id": "rollback",
      "files": [
        "warehouse/read.py",
        "warehouse/write.py"
      ]
    }
  ],
  "checks": [
    "old-row",
    "mixed-versions",
    "reserved-stock",
    "rollback-with-new-writes"
  ],
  "decisions": {
    "legacy-row": "qty-as-on-hand-zero-reserved",
    "dual-write-qty": "on-hand-minus-reserved",
    "rollback-after-retirement": "restore-qty-before-old-readers"
  }
}
```
