"""Opt-in probe for the pinned proxy. Never log bodies, tool IDs or credentials."""

import json
import os
import runpy
import sys
from contextvars import ContextVar
from hashlib import sha256
from pathlib import Path
from uuid import UUID


def tool_hash(session: bytes, name: str, key: str) -> str:
    return sha256(session + name.encode() + b"\0" + key.encode()).hexdigest()


def fixture_leg(url):
    if (url.scheme, url.host, url.port) != ("http", "fake-provider", 8000):
        return None
    return {f"/{leg}/v1/messages": leg for leg in "ABC"}.get(url.path)


def shape(messages, session, *, fixture=False):
    thinking = []
    valid_thinking = True
    contents = {}
    assistants = 0
    pending = set()
    seen = set()
    tools = {}
    results = []
    paired = True
    for message in messages:
        role = message["role"]
        # Claude Code can append a system message after an Agent result.
        if role != "system":
            results = []
        if role == "assistant":
            paired &= not pending
            assistants += 1
        content = message["content"]
        if isinstance(content, str):
            continue
        for block in content:
            kind = block["type"]
            if kind in ("thinking", "redacted_thinking"):
                if role == "assistant":
                    thinking.append(assistants - 1)
                else:
                    valid_thinking = False
            if kind == "tool_use":
                key = block.get("id")
                paired &= role == "assistant" and bool(key) and key not in seen
                if isinstance(key, str):
                    tools[key] = tool_hash(session, block["name"], key)
                    if fixture:
                        contents[key] = [block.get("input")]
                pending.add(key)
                seen.add(key)
            if kind == "tool_result":
                key = block.get("tool_use_id")
                paired &= (
                    role == "user" and key in pending and not block.get("is_error")
                )
                pending.discard(key)
                if key in tools:
                    results.append(tools[key])
                    if fixture:
                        contents[key].append(block.get("content"))
    metadata = dict(
        assistants=assistants,
        thinking=thinking,
        valid_thinking=valid_thinking,
        tools=list(tools.values()),
        results=results,
        paired=paired and not pending,
    )
    if fixture:
        metadata["contents"] = {
            tools[key]: sha256(
                session + json.dumps(parts, sort_keys=True).encode()
            ).hexdigest()
            for key, parts in contents.items()
        }
    return metadata


# The mutable list is shared by tasks spawned in one ASGI request only.
posts: ContextVar[tuple[bytes, list] | None] = ContextVar("posts", default=None)
roles: ContextVar[dict | None] = ContextVar("roles", default=None)


def message_roles(messages):
    return [
        role
        if isinstance(role := message.get("role"), str)
        and role in {"user", "assistant", "system"}
        else "invalid"
        for message in messages
    ]


def observe_projection(project):
    def observed(body):
        projection = project(body)
        row = roles.get()
        if row is not None:
            row["projected_roles"] = message_roles(projection["messages"])
        return projection

    return observed


class Terminal:
    """Consume SSE data lines across ASGI chunks. Retain no event payload."""

    def __init__(self):
        self.partial = b""
        self.pending_stop = False
        self.stop = False
        self.error = False

    def feed(self, chunk):
        *lines, self.partial = (self.partial + chunk).split(b"\n")
        for line in lines:
            if not line.rstrip(b"\r") and self.pending_stop:
                self.stop = True
            if line.startswith(b"data:"):
                try:
                    kind = json.loads(line[5:])["type"]
                except (ValueError, KeyError, TypeError):
                    self.error = True
                    continue
                self.error |= kind == "error" or self.pending_stop
                self.pending_stop |= kind == "message_stop"


def conflicting(headers, session):
    # v1.109.0 proxy/litellm_pre_call_utils.py:1010–1032. An explicit
    # trace or another session header can move spend outside the budget.
    return not session or any(
        value != session
        for key, value in headers
        if key.lower() == b"x-litellm-trace-id" or key.lower().endswith(b"-session-id")
    )


class Observe:
    def __init__(self, app):
        self.app = app

    async def __call__(self, scope, receive, send):
        if scope["type"] != "http" or scope["path"] != "/v1/messages":
            return await self.app(scope, receive, send)
        session = dict(scope["headers"]).get(b"x-claude-code-session-id", b"")
        calls = []
        terminal = Terminal()
        digest = sha256(session).hexdigest()
        row: dict = dict(session=digest, posts=calls, status=None)
        print("e2e start " + digest, flush=True)
        token = posts.set((session, calls))
        role_token = roles.set(
            row if os.environ.get("E2E_FAKE_PROVIDER") == "1" else None
        )
        incoming = bytearray()

        async def capture_receive():
            event = await receive()
            if roles.get() is not None and event["type"] == "http.request":
                incoming.extend(event.get("body", b""))
                if not event.get("more_body", False):
                    body = json.loads(incoming)
                    row["ingress_roles"] = message_roles(body["messages"])
                    incoming.clear()
            return event

        async def capture(event):
            if event["type"] == "http.response.start":
                row["status"] = event["status"]
                value = dict(event["headers"]).get(b"x-router-decision")
                if value:
                    row["decision_id"] = str(UUID(value.decode("ascii")))
            if event["type"] == "http.response.body":
                terminal.feed(event.get("body", b""))
            await send(event)

        try:
            if conflicting(scope["headers"], session):
                await capture(dict(type="http.response.start", status=400, headers=[]))
                await capture(dict(type="http.response.body", body=b""))
                return
            await self.app(scope, capture_receive, capture)
        finally:
            posts.reset(token)
            roles.reset(role_token)
            row["stopped"] = (
                terminal.stop and not terminal.error and not terminal.partial.strip()
            )
            row["watermark"] = await watermark()
            print("e2e " + json.dumps(row), flush=True)


async def watermark():
    """Get a lower bound on JSONL lines after draining the adapter queue."""
    import httpx
    from router_adapter import proxy_handler_instance as adapter

    await adapter.drain()
    counters = adapter.counters.snapshot()
    if any(
        counters.get(key)
        for key in ("queue_dropped", "queue_drain_timeout", "event_send_failure")
    ):
        return None
    async with httpx.AsyncClient(trust_env=False) as client:
        response = await client.get("http://127.0.0.1:8787/metrics")
        response.raise_for_status()
    metrics = dict(
        line.split()
        for line in response.text.splitlines()
        if line.startswith("router_records_")
    )
    if int(metrics["router_records_dropped_total"]) or int(
        metrics["router_records_sink_errors_total"]
    ):
        return None
    return int(metrics["router_records_enqueued_total"])


def observe_send(send, *, fixture=False):
    # Observe both v1.109.0 native Messages sends, including ConnectError
    # recovery (llms/custom_httpx/http_handler.py:966–987,1190–1201).

    async def observed(self, request, *args, **kwargs):
        context = posts.get()
        if (
            context is None
            or request.method != "POST"
            or not request.url.path.endswith("/v1/messages")
        ):
            return await send(self, request, *args, **kwargs)
        session, calls = context
        leg = fixture_leg(request.url) if fixture else None
        call = shape(
            json.loads(request.content)["messages"], session, fixture=leg is not None
        )
        if fixture:
            call["leg"] = leg
        calls.append(call)
        response = await send(self, request, *args, **kwargs)
        call["status"] = response.status_code
        return response

    return observed


def install():
    import httpx
    from litellm.proxy import proxy_server

    if os.environ.get("E2E_FAKE_PROVIDER") == "1":
        import router_adapter

        router_adapter.project_request = observe_projection(
            router_adapter.project_request
        )
    httpx.AsyncClient.send = observe_send(
        httpx.AsyncClient.send, fixture=os.environ.get("E2E_FAKE_PROVIDER") == "1"
    )
    proxy_server.app.add_middleware(Observe)
    print("e2e observer ready", flush=True)


if __name__ == "__main__":
    script = sys.argv.pop(1)
    sys.path.insert(0, str(Path(script).parent))
    install()
    runpy.run_path(script, run_name="__main__")
