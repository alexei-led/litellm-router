"""Run in litellm-1. Make one signed route call, without model inference."""

import json
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen
from uuid import uuid4

# The personal Compose container adds the mounted adapter to PYTHONPATH.
from router_adapter import proxy_handler_instance, uuid7  # pyright: ignore[reportMissingImports]

route = "/v1/route"
request = {
    "attempt_id": uuid7(),
    "call_id": None,
    "protocol": "anthropic-messages",
    "requested_model": "router/auto",
    "identity": {
        "tenant": "personal",
        "group": "smoke",
        "principal": "smoke",
        "session": str(uuid4()),
        "child": "main",
    },
    "allowed_models": ["claude-haiku-5-5", "claude-opus-5-5"],
    "request": {
        "max_tokens": 32,
        "messages": [
            {
                "role": "user",
                "content": [{"type": "text", "text": "Summarize a recipe for toast."}],
            }
        ],
    },
}
body = json.dumps(request, separators=(",", ":")).encode()
try:
    with urlopen(
        Request(
            f"http://127.0.0.1:8787{route}",
            data=body,
            headers=proxy_handler_instance._signed_headers(route, body),
        ),
        timeout=12,
    ) as response:
        print("Route HTTP", response.status, "attempt_id", request["attempt_id"])
except HTTPError as exc:
    raise SystemExit(f"Route HTTP {exc.code}; response withheld") from None
except (URLError, TimeoutError):
    raise SystemExit("No route response; do not retry without checking logs") from None
