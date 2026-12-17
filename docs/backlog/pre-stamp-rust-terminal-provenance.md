---
worth: later
where: src/adapter/router_adapter.py
added: 2026-12-13
---
# Terminal provenance on pre-stamp Rust LiteLLM releases

On a LiteLLM release with the native Rust path but without the provider-origin stamp, an upstream HTTP error can
fall back to the mapped class and omit the terminal outcome. Tagged v1.111.0 source:
`litellm/rust/crates/python-bridge/src/errors.rs:180-191`, `litellm/rust_bridge/host/routes/messages.py:1043-1055`,
`litellm/litellm_core_utils/exception_mapping_utils.py:699-705,2989-2999`. Runtime on 1.111.0 is NOT CHECKED.
Unknown: whether contract §5.2 admits the typed Rust context alone as provenance. If yes, add a loopback positive
control and missing/conflicting-provenance negative controls before changing terminal admission. Found by w-litellm
review during D54 (PR #143).
