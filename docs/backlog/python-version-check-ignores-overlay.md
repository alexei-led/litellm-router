---
worth: yes
where: tools/check-python-version.sh:45
added: 2026-12-13
---
# The CPython pin check reads only the base Compose image

`tools/check-python-version.sh` reads the base image even when the conformance matrix runs the latest overlay
(`tests/integration/compose-latest.yaml`). Both running fixtures check the LiteLLM package version, but the latest
container's exact CPython pin is not checked by this helper. Resolve the image from the active Compose files and
update the script's checks in a separate tooling change. Found by w-litellm during D54 (PR #143).
