---
worth: later
where: docs/contract.md §5.1 and §10
added: 2026-12-13
---

# The image capability gate cannot see nested tool-result images

Section 5.1 projects tool-result text and drops non-text blocks. Section 10 requires image support for a conversation with images. An image embedded in `tool_result` can remain in the forwarded body but be absent from the service projection. Review the adapter and pinned LiteLLM path. If nested images survive forwarding, add a content-free presence flag or equivalent projection marker and a fixture with a positive and negative candidate. Do not project the image data. Pre-existing; deferred from PR #151.
