# LiteLLM adapter

- Validate behavior against the LiteLLM pin in [test requirements](tests/requirements-litellm.txt). Distinguish the pinned Python tests, the gateway integration image, and the production gateway when reporting evidence.
- For guardrail tests, prove the candidate actually resolves the expected pipeline before asserting that the adapter rejects the rewrite. An unresolved guardrail is not evidence of an empty rule set.
- Keep the production stream terminal seam **NOT CHECKED** until the [E11](../../experiments/spike/E11.md) evidence closes it. Billing success alone does not establish stream completion.
