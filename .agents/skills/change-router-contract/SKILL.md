---
name: change-router-contract
description: Coordinate an approved router contract change across normative text, wire schema, Go and Python consumers, and shared fixtures. Use when a change alters a routing rule or the Go/Python wire protocol. For implementation that preserves the contract, use the affected package tests instead.
---

# Change the router contract

1. Identify the affected contract sections and gate rows. Land the approved contract PR before implementation. Use the pinned upstream source or a reproducible spike when a rule depends on LiteLLM behavior.
2. Trace the rule through `api/openapi.yaml`, `api/fixture-format.json`, the Go contract decoder and the Python adapter. Change only the representations that carry the rule. For a prose clarification, cite the matching code instead of changing the wire schema.
3. Update shared fixtures before changing either consumer. Distinguish old and new behavior and cover rejection in both consumers. For receipt or signing changes, check the signed HTTP vectors; for shared policy, cover both Table and Auto. Explain any engine-specific case.

Done when the PR cites the owner decision and distinguishing fixtures, and reports `make check-fast` results and any checks that did not run.
