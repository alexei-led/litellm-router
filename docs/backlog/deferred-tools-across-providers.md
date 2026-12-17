---
worth: yes
added: 2026-12-14
---
# Support Claude Code tool search across providers

Router sessions send every MCP tool definition on every request. The `ce llm work` launcher sets `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1` because any turn can reach Valar or DeepSeek. That setting turns off Claude Code tool search, and `ENABLE_TOOL_SEARCH` cannot turn it back on ([Claude Code MCP docs](https://code.claude.com/docs/en/mcp), "Configure tool search").

Evidence from the owner's work session on 2026-12-14 (Claude Code 2.1.346): 473 tools and 1.11 MB of schemas in each request, none deferred. The first request wrote 425,247 tokens to cache before any conversation. Auto-compact started at about 468k tokens and left about 26k, but the next request was again about 465k tokens. The session compacted four times in six minutes. One uncached Kimi request cost 1.08 USD. claude.ai connectors were about 90% of the schema bytes. The owner's interim fix is `ENABLE_CLAUDEAI_MCP_SERVERS=false` in the launcher, which removes connectors from router sessions.

Target: the launcher keeps tool search on, and the adapter makes each request valid for its target. For an Anthropic target, forward `defer_loading` tool fields, `tool_reference` blocks and the matching `anthropic-beta` value. For a target without tool search, remove deferred tools that no `tool_reference` names, put the referenced definitions inline, and convert `tool_reference` blocks to plain text. The request must stay valid after a cross-provider move in either direction (contract "Cross-provider moves"). Context fit and cost must count only the definitions that the target receives (`tools_chars`).

This changes request shaping, so it needs an owner decision and a separate contract PR. Before the design, check at the pinned LiteLLM tag whether LiteLLM forwards `defer_loading` and `tool_reference` on the Anthropic route. Check which Valar models accept them. Also check how Claude Code 2.1.305 and later retries a request without tool search after a 400 or 422.
