"""Start the pinned proxy with relay headers on native token counts."""

import os
import re
import sys
from pathlib import Path
from urllib.parse import urlsplit

import httpx


def read_count_header(path):
    name, _, value = (
        Path(path).read_text(encoding="ascii").rstrip("\r\n").partition(":")
    )
    value = value.strip()
    if (
        not re.fullmatch(r"[Xx]-[A-Za-z0-9-]+", name)
        or name.lower() == "x-claude-proxy-key"
        or not re.fullmatch(r"[ -~]+", value)
    ):
        raise ValueError(
            "expected one nonempty X- header in the relay count header file"
        )
    return name.lower(), value


class RelayCountClient:
    def __init__(self, client, relay_keys, extra_headers):
        self.client = client
        self.relay_keys = relay_keys
        self.extra_headers = extra_headers

    async def post(self, url, *, headers, **kwargs):
        # The native count endpoint does not copy deployment extra_headers.
        # Add the local credential only for the exact relay destinations.
        target = urlsplit(str(url))
        if (
            target.scheme == "http"
            and target.path == "/v1/messages/count_tokens"
            and target.netloc in self.relay_keys
        ):
            headers = {
                **headers,
                "Host": target.netloc.replace("host.docker.internal", "127.0.0.1"),
                "X-Claude-Proxy-Key": self.relay_keys[target.netloc],
            }
            if extra := self.extra_headers.get(target.netloc):
                name, value = extra
                headers = {k: v for k, v in headers.items() if k.lower() != name}
                headers[name] = value
            async with httpx.AsyncClient(
                trust_env=False, follow_redirects=False
            ) as client:
                response = await client.post(url, headers=headers, **kwargs)
                return response.raise_for_status()
        return await self.client.post(url, headers=headers, **kwargs)


def serve_with_relay_counts(profile):
    from litellm.llms.anthropic.count_tokens import handler
    from start import serve

    if profile == "personal":
        relay_keys = {
            "host.docker.internal:43171": os.environ["PERSONAL_RELAY_KEY"],
            "host.docker.internal:43174": os.environ["CODEX_PERSONAL_RELAY_KEY"],
        }
    elif profile == "work":
        relay_keys = {
            "host.docker.internal:43172": os.environ["WORK_RELAY_KEY"],
            "host.docker.internal:43176": os.environ["WORK_SSO_RELAY_KEY"],
        }
    else:
        raise ValueError("expected personal or work relay profile")
    extra_headers = {}
    if profile == "work" and (path := os.environ.get("WORK_RELAY_COUNT_HEADER_FILE")):
        extra_headers["host.docker.internal:43172"] = read_count_header(path)
    get_client = handler.get_async_httpx_client

    def count_client(*args, **kwargs):
        return RelayCountClient(get_client(*args, **kwargs), relay_keys, extra_headers)

    # Scope this override to the pinned native count handler, not the shared client.
    handler.get_async_httpx_client = count_client
    serve()


if __name__ == "__main__":
    serve_with_relay_counts(sys.argv[1] if len(sys.argv) > 1 else "work")
