---
worth: later
where: .github/workflows/release.yml:64
added: 2026-12-13
---

# Make the release publish step testable

The release dry run checks the generated bundle, but it does not exercise the publish step. #121 ran that step once offline with a mocked `gh`. The value of a repeatable test is open: decide it when the project adopts a YAML reader for workflow tests or moves the publish logic into a separate script that can be tested.
