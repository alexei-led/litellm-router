"""Send only synthetic traffic through the client-facing ingress."""

import json
from urllib.error import HTTPError
from urllib.request import Request, urlopen

PROMPT = "conformance-prompt-canary-8f1d"
METADATA = "conformance-metadata-canary-e992"
OAUTH = "sk-ant-oat-TEST"
CLIENT_API_KEY = "fixture-client-api-key"


def body(text=PROMPT, *, model="router/auto", stream=False, messages=None):
    return {
        "model": model,
        "max_tokens": 128,
        "stream": stream,
        "messages": messages or [{"role": "user", "content": text}],
        "metadata": {"user_id": METADATA},
    }


def open_reply(
    ingress,
    payload,
    session=None,
    child=None,
    *,
    path="/v1/messages",
    credentials=False,
    proxy=None,
):
    headers = {"Content-Type": "application/json", "anthropic-version": "2023-06-01"}
    if proxy:
        headers["x-fixture-proxy"] = proxy
    if credentials:
        headers.update(
            {
                "Authorization": f"Bearer {OAUTH}",
                "x-api-key": CLIENT_API_KEY,
                "anthropic-beta": "oauth-2025-04-20",
            }
        )
    if session:
        headers["x-claude-code-session-id"] = session
    if child:
        headers["x-claude-code-agent-id"] = child
    request = Request(ingress + path, json.dumps(payload).encode(), headers)
    try:
        return urlopen(request, timeout=10)
    except HTTPError as error:
        return error


def send(
    ingress,
    payload,
    session=None,
    child=None,
    *,
    path="/v1/messages",
    credentials=False,
    proxy=None,
):
    with open_reply(
        ingress,
        payload,
        session,
        child,
        path=path,
        credentials=credentials,
        proxy=proxy,
    ) as reply:
        return reply.status, reply.headers, reply.read().decode()


BYPASS_INPUTS = {
    "/v1/chat/completions": {
        "model": "router/conformance-openai",
        "messages": [{"role": "user", "content": PROMPT}],
        "temperature": 1,
    },
    "/v1/responses": {
        "model": "router/conformance-openai",
        "input": PROMPT,
        "store": False,
    },
}
