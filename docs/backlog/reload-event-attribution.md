---
worth: later
where: src/service/internal/flow/event.go:151
added: 2026-12-13
---
# Catalog reload can change attribution for in-flight events

Attempt and outcome events use the catalog active when the event arrives. A reload can remap an in-flight routed alias to a different gateway group, or reuse a name as an alias in one catalog version and as a gateway group in another. The event can then put a hold on the wrong group or account, or settle to a group that did not serve the request. The disjoint-name check in PR #139 applies within one catalog, not across versions.

Unknown: whether receipts must pin the catalog version to preserve decision-time attribution, or whether an operator rule that preserves names and defaults until in-flight receipts expire is sufficient.
