---
worth: yes
added: 2026-12-14
---
# Claude Code does not show which model served a turn

Claude Code shows only `router/auto` for every turn. The response header `x-router-decision` carries only the
decision ID ([contract §4](../contract.md#4-adapter-hooks-litellm-v11090-and-later)). The served alias and effort are
in the router decision log and the LiteLLM spend log, so a user cannot see a provider change or a wrong effort without
reading logs. In work session 9cf221b0 (2026-12-14) the served provider changed 6 times in 12 minutes and nothing in
the client showed it.

The previous `claude-model-router` had a status line segment for this. Options: a status line command that reads the
decision for the last request by decision ID, or a `/router` command that prints it. Either needs a read path from the
client side to the decision record; adding the alias to the header changes the contract and needs an owner decision.
