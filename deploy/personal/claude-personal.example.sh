#!/bin/sh
# Run only from the owner's personal login, with no project settings or MCP.
set +x
set -eu
key_file=${HOME}/.config/litellm-model-router/personal.key
if ! IFS= read -r key <"$key_file" || [ -z "$key" ]; then
    printf '%s\n' 'Missing personal virtual key' >&2
    exit 1
fi
unset ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN CLAUDE_CODE_OAUTH_TOKEN \
    CLAUDE_CODE_USE_BEDROCK CLAUDE_CODE_USE_VERTEX CLAUDE_CODE_USE_FOUNDRY \
    CLAUDE_CODE_SIMPLE CLAUDE_CODE_GATEWAY_HINT_HEADERS CLAUDECODE
export CLAUDE_CONFIG_DIR="$HOME/.claude"
export ANTHROPIC_BASE_URL=http://127.0.0.1:4000
export ANTHROPIC_CUSTOM_HEADERS="x-litellm-api-key: Bearer $key"
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
unset key
exec claude -p --setting-sources '' --settings '{"disableAllHooks":true}' \
    --strict-mcp-config --tools '' --no-session-persistence \
    --model claude-haiku-5-5 'Reply with exactly: local proxy smoke passed.'
