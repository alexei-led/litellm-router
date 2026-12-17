"""Run inside the live LiteLLM container; redirect stdout to a private file."""

import argparse
import json
import os
import sys
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen


def post(path, data):
    request = Request(
        f"http://127.0.0.1:4000{path}",
        data=json.dumps(data).encode(),
        headers={
            "Content-Type": "application/json",
            "x-litellm-api-key": f"Bearer {os.environ['LITELLM_MASTER_KEY']}",
        },
    )
    try:
        with urlopen(request, timeout=10) as response:
            return json.load(response)
    except HTTPError as exc:
        raise SystemExit(f"{path}: HTTP {exc.code}; response withheld") from None
    except (URLError, TimeoutError, ValueError):
        raise SystemExit(f"{path}: no valid response") from None


parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--tenant", choices=("personal", "work"), default="personal")
args = parser.parse_args()
models = [
    "router/auto",
    "router/auto-cost",
    "router/auto-balanced",
    "router/auto-quality",
    "claude-haiku-5-5",
    "claude-opus-5-5",
    "claude-sonnet-5-5",
    "claude-sonnet-5",
    "gpt-6.1-terra",
    "gpt-6.2-sol",
    "gpt-6.3-astra",
]
if args.tenant == "work":
    models += [
        f"valar-{model}-{auth}"
        for model in ("deepseek", "glm-flash", "glm", "glm-fast", "kimi", "kimi-fast")
        for auth in ("sso", "key")
    ]
else:
    models += ["gpt-6-luna", "deepseek-flash", "glm-5.4", "glm-5.3-flash"]
team = post("/team/new", {"team_alias": args.tenant, "models": models})
user = post("/user/new", {"user_role": "internal_user", "auto_create_key": False})
post(
    "/team/member_add",
    {
        "team_id": team["team_id"],
        "member": {"user_id": user["user_id"], "role": "user"},
    },
)
result = post(
    "/key/generate",
    {
        "team_id": team["team_id"],
        "user_id": user["user_id"],
        "max_budget": 150,
        "models": models,
        "metadata": {"tenant_id": args.tenant},
        "allowed_routes": ["/v1/messages", "/v1/messages/count_tokens"],
    },
)
if not isinstance(result.get("key"), str) or not result["key"].startswith("sk-"):
    sys.exit("No virtual key returned")
print(result["key"])
