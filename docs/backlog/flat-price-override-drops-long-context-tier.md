---
worth: yes
where: deploy/personal/litellm.work.example.yaml:11
added: 2026-12-15
---

# Flat price overrides drop the long-context price tier

The deploy examples set flat `input_cost_per_token`, `output_cost_per_token` and
`cache_read_input_token_cost` in `litellm_params` (19 entries in the work example, 11 in the personal
example). A flat override replaces the model's price entry. For `claude-haiku-5-5` the provider charges ×5
for input above 100K tokens (input, output and cache read), so SpendLogs under-meters every long-context
Haiku call. Stage 2 found this in the experiment's cost recomputation: the missing tier was $1.53 on
L-c3-bal, $6.24 on L-c3-cost and $0.22 on L-s1-bal. Budget gates that read SpendLogs see the low figure.

Fix: for each override, either remove it (if the pinned LiteLLM price entry has the right tiers) or add the
matching `*_above_100k_tokens` keys. Check which keys the pinned tag reads with `git show <tag>:<path>`
before writing them. Add a test that a >100K Haiku request is priced at the tier rate. Check other models
with long-context tiers in the same pass.
