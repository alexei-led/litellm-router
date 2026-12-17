---
worth: later
added: 2026-12-15
---

# Attribute the requested model and bypassed calls per request

Decision records do not always identify the model the client requested. Direct non-alias requests bypass
the adapter (`src/adapter/router_adapter.py:1466-1477`, contract §4) and emit no sidecar decision. An
experiment collector that joins records to turns by time can therefore attribute concurrent requests to the
wrong turn, or count a bypass as an alias decision. This surfaced in PR #190, which confirmed the
conflict-retry staging is contract-conformant (§7.3, AD-87, D61a); the attribution gap was out of scope there.

Possible fix: record the requested model in the decision or outcome record for routed calls, capture
equivalent metadata at the gateway for bypassed calls, and correlate each request and response with a
per-call id. A sidecar record alone cannot account for bypasses. Acceptance: synthetic concurrent alias and
direct-model requests stay distinguishable, and no bypass is attributed to a sidecar decision.

Open: this changes the records contract, so it needs an owner decision. Whether it is worth it depends on
whether Stage 3's collector can attribute per request from gateway logs alone. Decide after the Stage 3
collector reconciliation.
