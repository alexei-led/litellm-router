"""LiteLLM callback adapter for the router service (contract §4).

The adapter is the only part that knows the gateway. It has no policy and no route cache: it
projects the request, asks the Go service for a decision, guards that decision, applies it, and
reports the outcome. Everything it sends to the service is listed in contract §5; everything it
reads from LiteLLM is listed in contract §4 and the spike reports cited there.

Routing requires LiteLLM 1.109.0 or later and a recognized proxy surface. A config entry
loads the singleton:

    litellm_settings:
      callbacks: ["router_adapter.proxy_handler_instance"]

Each signed call checks the version of the configured HMAC key file. A change visible at that
path reloads the key without a restart. The config path comes from ``ROUTER_ADAPTER_CONFIG`` (default
``/etc/router/adapter.json``). The adapter never logs request text, headers, metadata or keys.
"""

import asyncio
import base64
import copy
import hashlib
import hmac
import inspect
import json
import logging
import math
import os
import re
import time
import uuid
from collections import deque
from collections.abc import (
    AsyncGenerator,
    AsyncIterable,
    Callable,
    Collection,
    Mapping,
    MutableMapping,
    Sequence,
)
from dataclasses import dataclass
from dataclasses import field as dataclass_field
from functools import cache, partial
from importlib import metadata as package_metadata
from typing import Any, Final, Literal
from urllib.parse import urlparse

import httpx
from litellm.integrations.custom_logger import CustomLogger
from packaging.version import InvalidVersion, Version

_PROXY_LOGGER = logging.getLogger("LiteLLM Proxy")
_MIN_LITELLM_VERSION: Final = Version("1.109.0")
_LATEST_TESTED_LITELLM_VERSION: Final = Version("1.113.4")
_PASSTHROUGH_WARNING_SECONDS: Final = 60.0
# LiteLLM v1.109.0: constants.py:1701, proxy/litellm_pre_call_utils.py:218-245,2036-2045.
_LITELLM_CHILD_SESSION_KEY: Final = "_complexity_router_child_session_id"
_LITELLM_SCOPE_ID_MAX_BYTES: Final = 256
_EFFORT_BETA: Final = "mid-conversation-output-config-2026-07-01"
_EFFORT_BETA_MODELS: Final = frozenset(
    f"anthropic/claude-{family}-5-5" for family in ("opus", "sonnet", "haiku")
)
_EFFORT_LEVELS: Final = frozenset({"low", "medium", "high", "xhigh", "max"})


WIRE_VERSION: Final = "2"
INTERNAL_KEY: Final = "_router_adapter"
DEFAULT_CONFIG_PATH: Final = "/etc/router/adapter.json"
CONFIG_ENV: Final = "ROUTER_ADAPTER_CONFIG"

# The wire paths exclude the adapter-owned /stream_options removal (§5.3).
PATCH_PATHS: Final[frozenset[str]] = frozenset(
    {"/thinking", "/thinking/type", "/thinking/budget_tokens", "/output_config/effort"}
)

_STREAM_OPTIONS_REMOVE: Final = {"op": "remove", "path": "/stream_options"}

# Contract §5.1 projection bounds.
SYSTEM_CLIP: Final = 4000
SYSTEM_HEAD: Final = 2000
TOOL_RESULT_CLIP: Final = 8000
TOOL_RESULT_HEAD: Final = 4000
FINGERPRINT_TEXT_CLIP: Final = 512

# Contract §5.1 ``act`` inputs, ported from claude-model-router lib/facts.mjs:156-217.
FILE_EDIT_TOOLS: Final[frozenset[str]] = frozenset(
    {"Edit", "Write", "MultiEdit", "NotebookEdit"}
)
DOC_PATH: Final = re.compile(
    r"\.(?:md|mdx|rst|txt)$|(?:^|[\\/])docs[\\/]", re.IGNORECASE
)
READ_COMMANDS: Final[frozenset[str]] = frozenset(
    {"cat", "ls", "grep", "rg", "find", "head", "tail", "cd"}
)
READ_GIT: Final[frozenset[str]] = frozenset({"status", "log", "diff", "show"})
COMMAND_SEPARATORS: Final = re.compile(r"&&|\|\||[;|&\n]")
WRITING_FIND: Final = re.compile(r"\s-(?:exec|execdir|ok|okdir|delete)\b")


class ServiceFault(Exception):
    """The service did not return a usable decision (transport, status or shape)."""


class RouteStatus(ServiceFault):
    def __init__(self, status: int) -> None:
        self.status = status


def _litellm_scope_id(value: object) -> str | None:
    if (
        not isinstance(value, str)
        or not 1 <= len(value) <= _LITELLM_SCOPE_ID_MAX_BYTES
        or "\x1f" in value
    ):
        return None
    try:
        return (
            value if len(value.encode("utf-8")) <= _LITELLM_SCOPE_ID_MAX_BYTES else None
        )
    except UnicodeEncodeError:
        return None


@dataclass(frozen=True)
class AdapterConfig:
    """Adapter configuration. Contract §4 gives the timeout and queue values."""

    service_url: str = "http://127.0.0.1:8787"
    key_file: str = ""
    default_tenant: str | None = None
    default_group: str | None = None
    routed_aliases: tuple[str, ...] | None = None
    stream_success_groups: tuple[str, ...] = ()

    @classmethod
    def from_mapping(cls, raw: Mapping[str, Any]) -> "AdapterConfig":
        service_url = raw.get("service_url", cls.service_url)
        key_file = raw.get("key_file")
        if (
            not isinstance(service_url, str)
            or not isinstance(key_file, str)
            or not key_file
        ):
            raise TypeError("adapter config needs string service_url and key_file")
        default_tenant = raw.get("default_tenant")
        if "default_tenant" in raw and not isinstance(default_tenant, str):
            raise TypeError("adapter default_tenant must be a string")
        default_group = raw.get("default_group")
        if "default_group" in raw and _litellm_scope_id(default_group) is None:
            raise ValueError("adapter default_group must be a valid scope ID")
        aliases = raw.get("routed_aliases")
        if "routed_aliases" in raw and not isinstance(aliases, list):
            raise TypeError("adapter routed_aliases must be an array of names")
        groups = raw.get("stream_success_groups", [])
        if not isinstance(groups, list):
            raise TypeError("adapter stream_success_groups must be an array of names")
        return cls(
            service_url,
            key_file,
            default_tenant,
            default_group,
            tuple(aliases) if aliases is not None else None,
            tuple(groups),
        )

    def __post_init__(self) -> None:
        url = urlparse(self.service_url)
        if (
            url.scheme != "http"
            or url.hostname != "127.0.0.1"
            or url.username is not None
            or url.path not in {"", "/"}
            or url.query
            or url.fragment
        ):
            raise ValueError("adapter service_url must be a loopback HTTP origin")
        if self.default_tenant is not None and not re.fullmatch(
            r"[A-Za-z0-9._@/+\-]{1,128}", self.default_tenant
        ):
            raise ValueError("adapter default_tenant must be a valid catalog tenant ID")

        if (
            self.default_group is not None
            and _litellm_scope_id(self.default_group) is None
        ):
            raise ValueError("adapter default_group must be a valid scope ID")
        if self.routed_aliases is not None and (
            not self.routed_aliases
            or not all(
                isinstance(name, str) and re.fullmatch(r"[^\s\ufeff]+", name)
                for name in self.routed_aliases
            )
        ):
            raise ValueError(
                "adapter routed_aliases must contain non-empty names without whitespace"
            )

        if not isinstance(self.stream_success_groups, tuple) or not all(
            isinstance(name, str) and name.strip()
            for name in self.stream_success_groups
        ):
            raise ValueError(
                "adapter stream_success_groups must contain non-empty names"
            )

    def routes_alias(self, model: object) -> bool:
        return isinstance(model, str) and (
            model.startswith("router/")
            if self.routed_aliases is None
            else model in self.routed_aliases
        )

    @classmethod
    def from_file(cls, path: str) -> "AdapterConfig":
        with open(path, "rb") as handle:
            raw = json.loads(handle.read())
        if not isinstance(raw, Mapping):
            raise TypeError("adapter config must be a JSON object")
        return cls.from_mapping(raw)


def default_config_path() -> str:
    return os.environ.get(CONFIG_ENV, DEFAULT_CONFIG_PATH)


def sign(key: bytes, timestamp_ms: int, method: str, path: str, body: bytes) -> str:
    """Contract §5 request signature."""
    message = (
        str(timestamp_ms).encode("ascii")
        + b"\n"
        + method.encode("ascii")
        + b"\n"
        + path.encode("utf-8")
        + b"\n"
        + body
    )
    return hmac.new(key, message, hashlib.sha256).hexdigest()


def uuid7() -> str:
    """An RFC 9562 UUIDv7. Python 3.13 has no ``uuid.uuid7``."""
    millis = int(time.time() * 1000) & ((1 << 48) - 1)
    randomness = int.from_bytes(os.urandom(10), "big")
    value = (
        (millis << 80)
        | (0x7 << 76)
        | (((randomness >> 68) & 0xFFF) << 64)
        | (0b10 << 62)
        | (randomness & ((1 << 62) - 1))
    )
    return str(uuid.UUID(int=value))


def _as_int(value: object) -> int | None:
    if isinstance(value, bool) or not isinstance(value, int):
        return None
    return value


def _clip_head_tail(text: str, total: int, head: int) -> str:
    if len(text) <= total:
        return text
    tail = total - head
    return text[:head] + (text[-tail:] if tail else "")


# ---------------------------------------------------------------------------
# Projection (contract §5.1)


def _first_text(content: object) -> str | None:
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        for block in content:
            if isinstance(block, Mapping) and block.get("type") == "text":
                text = block.get("text")
                return text if isinstance(text, str) else None
    return None


def _project_system(system: object) -> list[dict[str, str]]:
    blocks: list[object]
    if isinstance(system, str):
        blocks = [system]
    elif isinstance(system, list):
        blocks = system
    else:
        raise TypeError("system must be a string or a block array")
    projected: list[dict[str, str]] = []
    for block in blocks:
        if isinstance(block, str):
            text = block
        elif isinstance(block, Mapping) and block.get("type") == "text":
            text = block.get("text")
            if not isinstance(text, str):
                raise TypeError("system text block without text")
        else:
            continue
        projected.append(
            {"type": "text", "text": _clip_head_tail(text, SYSTEM_CLIP, SYSTEM_HEAD)}
        )
    return projected


def _normalize_tool_result(content: object) -> str:
    if isinstance(content, str):
        text = content
    elif isinstance(content, list):
        parts = []
        for block in content:
            if not isinstance(block, Mapping):
                raise TypeError("tool_result block must be an object")
            if block.get("type") != "text":
                continue
            value = block.get("text")
            if not isinstance(value, str):
                raise TypeError("tool_result text block without text")
            parts.append(value)
        text = "\n".join(parts)
    else:
        raise TypeError("tool_result content must be a string or a block array")
    return text


def _documentation_path(path: str) -> bool:
    return bool(DOC_PATH.search(path))


def _read_only_command(command: str) -> bool:
    """Port of claude-model-router ``readsOnly`` (lib/facts.mjs:246-260)."""
    if "`" in command or "$(" in command:
        return False
    bare = re.sub(r"'[^']*'|\"[^\"]*\"", '""', command)
    bare = re.sub(r"\d?>\s*&\d|\d?>\s*/dev/null", "", bare)
    if "<" in bare or ">" in bare or WRITING_FIND.search(bare):
        return False
    for part in COMMAND_SEPARATORS.split(bare):
        words = part.strip().split()
        if not words:
            continue
        if words[0] == "git":
            if len(words) < 2 or words[1] not in READ_GIT:
                return False
        elif words[0] not in READ_COMMANDS:
            return False
    return True


def _tool_act(name: str, tool_input: object) -> str:
    if name in FILE_EDIT_TOOLS:
        if not isinstance(tool_input, Mapping):
            return "other"
        path = tool_input.get("file_path", tool_input.get("notebook_path"))
        if not isinstance(path, str):
            return "other"
        return "docs" if _documentation_path(path) else "code"
    if name == "Bash":
        if not isinstance(tool_input, Mapping):
            return "other"
        command = tool_input.get("command")
        if not isinstance(command, str):
            return "other"
        return "read" if _read_only_command(command) else "ops"
    return "read"


def _compact_json_chars(value: object) -> int:
    return len(json.dumps(value, ensure_ascii=False, separators=(",", ":")))


def _project_block(block: object, role: str, sizes: dict[str, int]) -> dict[str, Any]:
    if not isinstance(block, Mapping):
        raise TypeError("content block must be an object")
    kind = block.get("type")
    if kind == "text":
        text = block.get("text")
        if not isinstance(text, str):
            raise TypeError("text block without text")
        return {"type": "text", "text": text}
    if kind == "image":
        return {"type": "image"}
    if kind == "tool_use":
        identifier = block.get("id")
        name = block.get("name")
        if not isinstance(identifier, str) or not isinstance(name, str):
            raise TypeError("tool_use block without id or name")
        tool_input = block.get("input")
        if role == "assistant" and isinstance(tool_input, Mapping):
            chars = _compact_json_chars(tool_input)
            sizes["tool_use_chars"] = sizes.get("tool_use_chars", 0) + chars
        return {
            "type": "tool_use",
            "id": identifier,
            "name": name,
            "act": _tool_act(name, tool_input),
        }
    if kind == "tool_result":
        identifier = block.get("tool_use_id")
        if not isinstance(identifier, str):
            raise TypeError("tool_result block without tool_use_id")
        is_error = block.get("is_error", False)
        if not isinstance(is_error, bool):
            raise TypeError("tool_result is_error must be a boolean")
        text = _normalize_tool_result(block.get("content", ""))
        sizes["tool_result_chars"] = sizes.get("tool_result_chars", 0) + len(text)
        return {
            "type": "tool_result",
            "tool_use_id": identifier,
            "is_error": is_error,
            "text": _clip_head_tail(text, TOOL_RESULT_CLIP, TOOL_RESULT_HEAD),
        }
    if kind in {"thinking", "redacted_thinking"}:
        text = block.get("thinking")
        if role == "assistant" and kind == "thinking" and isinstance(text, str):
            sizes["thinking_chars"] = sizes.get("thinking_chars", 0) + len(text)
        signature = block.get("signature")
        if isinstance(signature, str):
            material = signature.encode("utf-8")
        elif kind == "redacted_thinking" and isinstance(block.get("data"), str):
            material = str(block["data"]).encode("utf-8")
        else:
            raise TypeError("thinking block without signature or data")
        return {"type": kind, "signature_sha256": hashlib.sha256(material).hexdigest()}
    raise TypeError(f"unsupported content block type: {kind!r}")


def _project_message(message: object, sizes: dict[str, int]) -> dict[str, Any]:
    if not isinstance(message, Mapping):
        raise TypeError("message must be an object")
    role = message.get("role")
    if not isinstance(role, str):
        raise TypeError("message without role")
    content = message.get("content")
    if isinstance(content, str):
        blocks = [{"type": "text", "text": content}]
    elif isinstance(content, list):
        blocks = content
    else:
        raise TypeError("message content must be a string or a block array")
    return {
        "role": role,
        "content": [_project_block(block, role, sizes) for block in blocks],
    }


def _input_sizes(body: Mapping[str, Any]) -> dict[str, int]:
    sizes: dict[str, int] = {}
    if "system" in body:
        system = body["system"]
        blocks = [system] if isinstance(system, str) else system
        sizes["system_chars"] = sum(
            len(block if isinstance(block, str) else block["text"])
            for block in blocks
            if isinstance(block, str)
            or (isinstance(block, Mapping) and block.get("type") == "text")
        )
    if "tools" in body:
        sizes["tools_chars"] = _compact_json_chars(body["tools"])
    return sizes


def project_request(body: Mapping[str, Any]) -> dict[str, Any]:
    """Project an Anthropic Messages body (contract §5.1). Raises on malformed input."""
    messages = body.get("messages")
    if not isinstance(messages, list):
        raise TypeError("messages must be an array")
    sizes: dict[str, int] = {}
    projected: dict[str, Any] = {
        "messages": [_project_message(message, sizes) for message in messages]
    }

    if "system" in body:
        projected["system"] = _project_system(body["system"])
    if "tools" in body:
        tools = body["tools"]
        if not isinstance(tools, list):
            raise TypeError("tools must be an array")
        names = []
        for tool in tools:
            if not isinstance(tool, Mapping) or not isinstance(tool.get("name"), str):
                raise TypeError("tool without name")
            names.append({"name": tool["name"]})
        projected["tools"] = names
    for key in ("thinking", "output_config"):
        if key in body:
            value = body[key]
            if not isinstance(value, Mapping):
                raise TypeError(f"{key} must be an object")
            projected[key] = dict(value)

    max_tokens = body.get("max_tokens")
    if isinstance(max_tokens, bool) or not isinstance(max_tokens, (int, float)):
        raise TypeError("max_tokens must be an integer")
    projected["max_tokens"] = (
        int(max_tokens)
        if isinstance(max_tokens, float) and max_tokens.is_integer()
        else max_tokens
    )
    projected.update(_input_sizes(body))
    projected.update(sizes)
    return projected


# ---------------------------------------------------------------------------
# Reply validation, guard and apply helpers


def validate_route_reply(raw: object) -> dict[str, Any]:
    if not isinstance(raw, Mapping):
        raise ServiceFault("route reply is not an object")
    decision_id = raw.get("decision_id")
    receipt = raw.get("receipt")
    model = raw.get("model")
    if (
        not isinstance(decision_id, str)
        or not re.fullmatch(
            r"[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}",
            decision_id,
            re.IGNORECASE | re.ASCII,
        )
        or not isinstance(receipt, str)
        or not re.fullmatch(r"[A-Za-z0-9_-]{122,291}", receipt)
        or "model" not in raw
    ):
        raise ServiceFault("route reply without decision_id or receipt")
    if model is not None and not isinstance(model, str):
        raise ServiceFault("route reply model is neither string nor null")
    for key in ("patch", "history", "fallbacks"):
        if not isinstance(raw.get(key), list):
            raise ServiceFault(f"route reply {key} is not an array")
    if "effort_messages" in raw and (
        not isinstance(raw["effort_messages"], list) or not raw["effort_messages"]
    ):
        raise ServiceFault("route reply effort_messages is not an array")
    return {
        "effort_messages": raw.get("effort_messages", []),
        "decision_id": decision_id,
        "receipt": receipt,
        "model": model,
        "patch": raw["patch"],
        "history": raw["history"],
        "fallbacks": raw["fallbacks"],
    }


def _valid_effort_messages(controls: list[Any], messages: list[Any]) -> bool:
    previous = 0
    if len(controls) > 256:
        return False
    for entry in controls:
        if not isinstance(entry, Mapping) or set(entry) != {"before", "effort"}:
            return False
        before, effort = entry["before"], entry["effort"]
        if (
            type(before) is not int
            or not previous < before <= len(messages)
            or not isinstance(effort, str)
            or effort not in _EFFORT_LEVELS
        ):
            return False
        message = messages[before - 1]
        if message.get("role") != "user":
            return False
        content = message.get("content")
        if not content or (
            isinstance(content, list)
            and all(
                isinstance(block, Mapping) and block.get("type") == "tool_result"
                for block in content
            )
        ):
            return False
        previous = before
    return True


def _adaptive_effort_patch(op: Mapping[str, Any]) -> bool:
    if op["op"] != "set":
        return False
    value = op["value"]
    if op["path"] == "/thinking/type":
        return value == "adaptive"
    return op["path"] == "/thinking" and _adaptive_effort_thinking(value)


def _adaptive_effort_thinking(value: object) -> bool:
    return (
        isinstance(value, Mapping)
        and value.get("type") == "adaptive"
        and (
            set(value) == {"type"}
            or set(value) == {"type", "display"}
            and value["display"] in ("omitted", "summarized")
        )
    )


def valid_patch_op(op: object) -> bool:
    if not isinstance(op, Mapping):
        return False
    kind = op.get("op")
    path = op.get("path")
    if path == _STREAM_OPTIONS_REMOVE["path"]:
        return op == _STREAM_OPTIONS_REMOVE
    if not isinstance(path, str) or path not in PATCH_PATHS:
        return False
    if kind == "set":
        return set(op) == {"op", "path", "value"}
    if kind == "remove":
        return set(op) == {"op", "path"}
    return False


_RECOVERY_REMOVALS: Final = (
    {"op": "remove", "path": "/thinking"},
    {"op": "remove", "path": "/output_config/effort"},
)


def _is_recovery_patch(ops: list[Any]) -> bool:
    return all(removal in ops for removal in _RECOVERY_REMOVALS)


def _strips_thinking(ops: list[Any]) -> bool:
    return any(op["op"] == "strip_thinking" for op in ops)


def _covers_all_thinking(messages: list[Any], ops: list[Any]) -> bool:
    stripped = {
        ordinal
        for op in ops
        if op["op"] == "strip_thinking"
        for ordinal in op["ordinals"]
    }
    return all(
        ordinal in stripped
        for ordinal, message in enumerate(messages)
        if message["role"] == "assistant"
        and isinstance(content := message.get("content"), list)
        and any(block["type"] in {"thinking", "redacted_thinking"} for block in content)
    )


def valid_history_op(messages: list[Any], op: object) -> bool:
    if not isinstance(op, Mapping):
        return False
    kind = op.get("op")
    if kind == "strip_thinking":
        ordinals = op.get("ordinals")
        if not isinstance(ordinals, list):
            return False
        for ordinal in ordinals:
            if isinstance(ordinal, bool) or not isinstance(ordinal, int):
                return False
            if ordinal < 0 or ordinal >= len(messages):
                return False
            message = messages[ordinal]
            if not isinstance(message, Mapping) or message.get("role") != "assistant":
                return False
        return True
    if kind == "strip_keyword":
        ordinal = op.get("ordinal")
        keyword = op.get("keyword")
        if isinstance(ordinal, bool) or not isinstance(ordinal, int):
            return False
        if not isinstance(keyword, str) or not keyword:
            return False
        if ordinal < 0 or ordinal >= len(messages):
            return False
        last_user = max(
            (
                index
                for index, message in enumerate(messages)
                if isinstance(message, Mapping) and message.get("role") == "user"
            ),
            default=-1,
        )
        if ordinal != last_user:
            return False
        message = messages[ordinal]
        first_text = _first_text(
            message.get("content") if isinstance(message, Mapping) else None
        )
        if first_text is None:
            return False
        return first_text == keyword or first_text.startswith(keyword + " ")
    return False


def _strip_keyword(text: str, keyword: str) -> str:
    if text == keyword:
        return ""
    if text.startswith(keyword + " "):
        return text[len(keyword) + 1 :]
    return text


def apply_history(messages: list[Any], op: Mapping[str, Any]) -> None:
    if op["op"] == "strip_thinking":
        for ordinal in op["ordinals"]:
            message = messages[ordinal]
            content = (
                message.get("content") if isinstance(message, MutableMapping) else None
            )
            if isinstance(message, MutableMapping) and isinstance(content, list):
                message["content"] = [
                    block
                    for block in content
                    if not (
                        isinstance(block, Mapping)
                        and block.get("type") in {"thinking", "redacted_thinking"}
                    )
                ]
        return
    message = messages[op["ordinal"]]
    keyword = op["keyword"]
    content = message.get("content")
    if isinstance(content, str):
        message["content"] = _strip_keyword(content, keyword)
        return
    for block in content:
        if isinstance(block, MutableMapping) and block.get("type") == "text":
            block["text"] = _strip_keyword(block.get("text", ""), keyword)
            return


def _pointer_tokens(path: str) -> list[str]:
    return [token for token in path.split("/") if token]


def apply_patch(data: MutableMapping[str, Any], op: Mapping[str, Any]) -> None:
    tokens = _pointer_tokens(op["path"])
    if op["op"] == "set":
        node: Any = data
        for token in tokens[:-1]:
            child = node.get(token)
            if not isinstance(child, MutableMapping):
                child = {}
                node[token] = child
            node = child
        node[tokens[-1]] = copy.deepcopy(op["value"])
        return

    node = data
    for token in tokens[:-1]:
        child = node.get(token)
        if not isinstance(child, MutableMapping):
            return
        node = child
    node.pop(tokens[-1], None)
    # AD-1: a remove that leaves thinking or output_config empty removes that parent.
    if len(tokens) > 1:
        parent = data.get(tokens[0])
        if isinstance(parent, MutableMapping) and not parent:
            data.pop(tokens[0], None)


def output_fingerprint(response_obj: object) -> str | None:
    """Hash verified assistant material, not a redaction marker or absent output."""
    from litellm.constants import REDACTED_BY_LITELLM

    ids: list[str] = []
    texts: list[str] = []
    if isinstance(response_obj, Mapping) and isinstance(
        content := response_obj.get("content"), list
    ):
        for block in content:
            if not isinstance(block, Mapping):
                return None
            kind = block.get("type")
            if kind in {"tool_use", "text"}:
                value = block.get("id" if kind == "tool_use" else "text")
                if not isinstance(value, str) or value == REDACTED_BY_LITELLM:
                    return None
                (ids if kind == "tool_use" else texts).append(value)
    else:
        choices = getattr(response_obj, "choices", None)
        message = (
            getattr(choices[0], "message", None)
            if isinstance(choices, Sequence) and choices
            else None
        )
        if message is None:
            return None
        text = getattr(message, "content", None)
        if text == REDACTED_BY_LITELLM or (
            text is not None and not isinstance(text, str)
        ):
            return None
        texts = [text] if isinstance(text, str) else []
        ids = [call.id for call in (getattr(message, "tool_calls", None) or [])]
        if text is None and not ids:
            return None
    material = (
        json.dumps(ids, separators=(",", ":"), ensure_ascii=False)
        if ids
        else "".join(texts)[:FINGERPRINT_TEXT_CLIP]
    )
    return hashlib.sha256(material.encode("utf-8")).hexdigest()


def _legacy_http_status(context: BaseException | None) -> int | None:
    from litellm.llms.base_llm.chat.transformation import BaseLLMException

    if (
        not isinstance(context, BaseLLMException)
        or context.status_code_is_synthesized
        or not 400 <= context.status_code <= 599
    ):
        return None
    # LiteLLM can construct provider errors locally. Require their HTTP cause.
    current: BaseException | None = context
    seen: set[int] = set()
    while current is not None and id(current) not in seen:
        seen.add(id(current))
        if isinstance(current, httpx.HTTPStatusError):
            return (
                context.status_code
                if current.response.status_code == context.status_code
                else None
            )
        current = current.__cause__ or (
            None if current.__suppress_context__ else current.__context__
        )
    return None


def _rust_http_status(context: BaseException | None) -> int | None:
    try:
        from litellm.rust_bridge._native import RustUpstreamError
    except ImportError:
        return None
    # v1.113.4: python-bridge/src/errors.rs:208–225 creates this for HTTP replies.
    if isinstance(context, RustUpstreamError) and (
        len(context.args) == 2
        and type(context.args[0]) is int
        and isinstance(context.args[1], str)
    ):
        return context.args[0]
    return None


_ORIGIN_STATUS = "litellm_provider_origin_status"


def _verified_http_status(exception: BaseException) -> int | None:
    # v1.113.4: exception_mapping_utils.py:2910–2927 stamps the upstream status;
    # host/routes/messages.py:1231–1243,2167–2182 preserves the HTTP evidence.
    context = exception.__context__
    legacy = _legacy_http_status(context)
    if not hasattr(exception, _ORIGIN_STATUS):
        return legacy
    stamp = getattr(exception, _ORIGIN_STATUS)
    if (
        type(stamp) is int
        and 400 <= stamp <= 599
        and (stamp == legacy or stamp == _rust_http_status(context))
    ):
        return stamp
    return None


def _mapped_status(exception: BaseException) -> int | None:
    status = getattr(exception, "status_code", None)
    if type(status) is not int:
        return None
    if status == getattr(exception, "provider_status_code", None):
        # answered_status.py:42–53 (v1.110.0 and v1.113.4) copies the client
        # status into status_code but leaves the mapped HTTPX response intact.
        response = getattr(exception, "response", None)
        if isinstance(response, httpx.Response) and 400 <= response.status_code <= 599:
            return response.status_code
        return None  # The mapped status of this answered copy cannot be recovered.
    return status


def classify_exception(exception: BaseException) -> tuple[int | None, str | None]:
    """Contract §5.2 error class and mapped status."""
    from litellm.llms.base_llm.chat.transformation import BaseLLMException

    context = exception.__context__
    if hasattr(exception, _ORIGIN_STATUS):
        raw_status = _verified_http_status(exception)
    else:
        raw_status = (
            context.status_code
            if isinstance(context, BaseLLMException)
            and not context.status_code_is_synthesized
            else None
        )
    mapped_status = _mapped_status(exception)

    error_class: str | None = None
    if isinstance(raw_status, int) and not isinstance(raw_status, bool):
        error_class = {529: "overload", 429: "rate_limit", 500: "server"}.get(
            raw_status
        )
    if error_class is None and mapped_status is not None:
        if mapped_status == 429:
            error_class = "rate_limit"
        elif 500 <= mapped_status <= 599:
            error_class = "server"
        elif mapped_status == 404:
            error_class = "not_found"
        elif mapped_status == 401:
            error_class = "authentication"
        elif mapped_status == 403:
            error_class = "permission_denied"
        elif mapped_status == 400:
            error_class = "invalid_request"
    return mapped_status, error_class


def verified_pre_open_failure(exception: BaseException, provider: str | None) -> bool:
    """Only a real provider HTTP error before the response opens may send a failure outcome."""
    if provider is None or getattr(exception, "llm_provider", None) != provider:
        return False
    return (
        _verified_http_status(exception) is not None
        and _mapped_status(exception) is not None
    )


def _usage_from_object(usage: object) -> dict[str, int] | None:
    if not isinstance(usage, Mapping):
        return None
    outputs = _as_int(usage.get("output_tokens"))
    if outputs is None:
        outputs = _as_int(usage.get("completion_tokens"))
    if outputs is None:
        return None
    details = usage.get("prompt_tokens_details")
    details = details if isinstance(details, Mapping) else {}
    read = _as_int(details.get("cached_tokens"))
    write = _as_int(details.get("cache_write_tokens"))
    read = (
        read
        if read is not None
        else (_as_int(usage.get("cache_read_input_tokens")) or 0)
    )
    write = (
        write
        if write is not None
        else (_as_int(usage.get("cache_creation_input_tokens")) or 0)
    )
    inputs = _as_int(usage.get("input_tokens"))
    if inputs is None:
        inputs = _as_int(details.get("text_tokens"))
        if (
            inputs is None
            and (total := _as_int(usage.get("prompt_tokens"))) is not None
        ):
            inputs = max(0, total - read - write)
    return {
        "input": inputs or 0,
        "output": outputs,
        "cache_read": read,
        "cache_write": write,
    }


# ---------------------------------------------------------------------------
# Process-local helpers: counters, breaker, queue, hook context


class Counters:
    """Named counters, read by operations. No prompt text or identifiers."""

    def __init__(self) -> None:
        self._values: dict[str, int] = {}

    def inc(self, name: str, amount: int = 1) -> None:
        self._values[name] = self._values.get(name, 0) + amount

    def get(self, name: str) -> int:
        return self._values.get(name, 0)

    def snapshot(self) -> dict[str, int]:
        return dict(self._values)


class CircuitBreaker:
    """Contract §4: open after 5 failures in 10 s, half-open after 5 s, one probe."""

    def __init__(
        self,
        *,
        failures: int = 5,
        window_seconds: float = 10.0,
        half_open_seconds: float = 5.0,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        self._failures = failures
        self._window = window_seconds
        self._half_open = half_open_seconds
        self._clock = clock
        self._recent: deque[float] = deque()
        self._open_until: float | None = None
        self._probing = False
        self._generation = 0

    def allow(self) -> int | None:
        if self._open_until is not None:
            if self._clock() < self._open_until or self._probing:
                return None
            self._probing = True
        return self._generation

    def record_success(self, generation: int) -> None:
        if generation == self._generation and self._probing:
            self._recent.clear()
            self._open_until = None
            self._probing = False

    def release(self, generation: int) -> None:
        if generation == self._generation:
            self._probing = False

    def record_failure(self, generation: int) -> None:
        # An older in-flight call must not complete or extend the half-open probe.
        if generation != self._generation:
            return
        now = self._clock()
        if self._open_until is not None:
            self._open_until = now + self._half_open
            self._probing = False
            self._generation += 1
            return
        self._recent.append(now)
        while self._recent and now - self._recent[0] > self._window:
            self._recent.popleft()
        if len(self._recent) >= self._failures:
            self._open_until = now + self._half_open
            self._generation += 1


_STATELESS_RECEIPT_PREFIX: Final = base64.urlsafe_b64encode(b"\x01" + bytes(32)).decode(
    "ascii"
)


@dataclass
class _EventQueueState:
    loop: asyncio.AbstractEventLoop
    pending: deque[tuple[str, str, Mapping[str, Any], int]] = dataclass_field(
        default_factory=deque
    )
    in_flight: set[str] = dataclass_field(default_factory=set)
    ready: asyncio.Event = dataclass_field(default_factory=asyncio.Event)
    idle: asyncio.Event = dataclass_field(default_factory=asyncio.Event)
    tasks: list[asyncio.Task[None]] = dataclass_field(default_factory=list)

    async def take(self) -> tuple[str, str, Mapping[str, Any], int]:
        while True:
            # Pick the oldest eligible event without moving blocked events. This
            # preserves scope order and the global drop-oldest order.
            for i, item in enumerate(self.pending):
                scope = item[0]
                if scope not in self.in_flight:
                    del self.pending[i]
                    self.in_flight.add(scope)
                    return item
            self.ready.clear()
            await self.ready.wait()


class EventQueue:
    """Bounded drop-oldest backlog; at most one in-flight send per scope."""

    def __init__(
        self,
        sender: Callable[[str, Mapping[str, Any]], Any],
        *,
        size: int,
        timeout_seconds: float,
        counters: Counters,
        senders: int = 1,
    ) -> None:
        if size < 1 or senders < 1:
            raise ValueError("queue size and sender count must be positive")
        self._sender = sender
        self._size = size
        self._timeout = timeout_seconds
        self._counters = counters
        self._senders = senders
        self.observe_wait: Callable[[str, Mapping[str, Any], int], None] | None = None
        self._state: _EventQueueState | None = None

    def put(self, path: str, payload: Mapping[str, Any]) -> None:
        loop = asyncio.get_running_loop()
        state = self._state
        if state is None or state.loop is not loop:
            state = self._state = _EventQueueState(loop)
            state.tasks = [
                loop.create_task(self._run(state)) for _ in range(self._senders)
            ]
        if len(state.pending) == self._size:
            state.pending.popleft()
            self._counters.inc("queue_dropped")
        receipt = payload.get("receipt")
        # §7.5: 44 base64url characters encode the version byte and 32-byte
        # scope hash exactly. Stateless receipts share no state; key by receipt.
        # This is only a scheduling key. The sidecar still verifies the MAC.
        scope = ""
        if isinstance(receipt, str) and len(receipt) >= 44:
            scope = receipt[:44]
            if scope == _STATELESS_RECEIPT_PREFIX:
                scope = receipt
        state.idle.clear()
        state.pending.append(
            (scope, path, payload, time.monotonic_ns() if self.observe_wait else 0)
        )
        state.ready.set()

    async def drain(self, timeout_seconds: float = 5.0) -> None:
        state = self._state
        if state is None:
            return
        try:
            async with asyncio.timeout(timeout_seconds):
                await state.idle.wait()
        except TimeoutError:
            self._counters.inc("queue_drain_timeout")

    async def aclose(self) -> None:
        state = self._state
        if state is None or state.loop is not asyncio.get_running_loop():
            return
        await self.drain()
        for task in state.tasks:
            task.cancel()
        await asyncio.gather(*state.tasks, return_exceptions=True)
        self._state = None

    async def _run(self, state: _EventQueueState) -> None:
        while True:
            scope, path, payload, enqueued = await state.take()
            if self.observe_wait is not None and enqueued:
                try:
                    self.observe_wait(path, payload, time.monotonic_ns() - enqueued)
                except Exception:  # noqa: BLE001 - diagnostics cannot suppress delivery
                    self._counters.inc("queue_observer_error")
            try:
                async with asyncio.timeout(self._timeout):
                    await self._sender(path, payload)
            except Exception:  # noqa: BLE001 - a lost event is counted, never raised
                self._counters.inc("event_send_failure")
            finally:
                state.in_flight.remove(scope)
                state.ready.set()
                if not state.pending and not state.in_flight:
                    state.idle.set()


class _NativeStream:
    """Iterator-local proof only. Never attach a frame or parsed content to the stamp."""

    FRAME_LIMIT = 64 * 1024

    def __init__(self) -> None:
        self.frame = bytearray()
        self.started = False
        self.stopped = False

    def feed(self, chunk: object) -> None:
        if isinstance(chunk, str):
            # Bound transcoding even if one text chunk coalesces many frames.
            block = self.FRAME_LIMIT // 4
            for offset in range(0, len(chunk), block):
                self.feed(chunk[offset : offset + block].encode("utf-8"))
            return
        if not isinstance(chunk, (bytes, bytearray)):
            raise ValueError
        offset = 0
        while offset < len(chunk):
            newline = chunk.find(b"\n", offset)
            end = newline + 1 if newline >= 0 else len(chunk)
            if len(self.frame) + end - offset > self.FRAME_LIMIT:
                raise ValueError
            self.frame.extend(chunk[offset:end])
            offset = end
            if self.frame in (b"\n", b"\r\n"):
                self.frame.clear()
            elif self.frame.endswith((b"\n\n", b"\n\r\n")):
                self._event(self.frame.decode("utf-8").replace("\r\n", "\n"))
                self.frame.clear()

    @staticmethod
    def _unique_fields(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
        fields = dict(pairs)
        if len(fields) != len(pairs):
            raise ValueError
        return fields

    @staticmethod
    def _invalid_constant(value: str) -> None:
        # Python's JSON decoder otherwise accepts NaN and Infinity.
        raise ValueError

    def _event(self, frame: str) -> None:
        if "\r" in frame:
            raise ValueError
        event = None
        data = []
        for line in frame[:-2].split("\n"):
            if line.startswith(":"):
                continue
            name, sep, value = line.partition(":")
            if not sep:
                raise ValueError
            if name == "event" and event is None:
                event = value.removeprefix(" ")
            elif name == "data":
                data.append(value.removeprefix(" "))
            else:
                raise ValueError
        if event is None and not data:  # Comment-only keepalive.
            return
        body = json.loads(
            "\n".join(data),
            object_pairs_hook=self._unique_fields,
            parse_constant=self._invalid_constant,
        )
        if not event or not isinstance(body, dict) or body.get("type") != event:
            raise ValueError
        if event == "ping":
            return
        if self.stopped or event == "error":
            raise ValueError
        if event == "message_start" and not self.started:
            self.started = True
        elif not self.started or event == "message_start":
            raise ValueError
        elif event == "message_stop":
            self.stopped = True
        elif event not in (
            "content_block_start",
            "content_block_delta",
            "content_block_stop",
            "message_delta",
        ):
            raise ValueError


class _AttemptStamp:
    # Not a JSON object: a client cannot construct a trusted stamp. Keep the receipt out of repr.
    __slots__ = (
        "decision_id",
        "failed_providers",
        "opened",
        "receipt",
        "stream_candidate",
        "stream_state",
        "streamed",
        "terminal",
    )

    def __init__(self, receipt: str, decision_id: str, streamed: bool) -> None:
        self.receipt = receipt
        self.decision_id = decision_id
        self.streamed = streamed
        self.stream_state: Literal["pending", "observing", "complete", "invalid"] = (
            "pending"
        )
        self.stream_candidate: dict[str, Any] | None = None
        self.failed_providers: dict[str, str] | None = None
        self.opened = False
        self.terminal = False

    def invalidate_stream(self) -> None:
        self.stream_state = "invalid"
        self.stream_candidate = None

    def __deepcopy__(self, memo: dict) -> "_AttemptStamp":
        return self


class RouterAdapter(CustomLogger):
    """Contract §4 hooks. Every hook fails open: it returns data unchanged and counts."""

    def __init__(
        self,
        config: AdapterConfig | None = None,
        *,
        http_client: httpx.AsyncClient | None = None,
        clock: Callable[[], float] = time.monotonic,
        wall_clock_ms: Callable[[], int] | None = None,
        uuid_factory: Callable[[], str] = uuid7,
        counters: Counters | None = None,
    ) -> None:
        super().__init__()
        self._warned_litellm: set[str] = set()
        self._clock = clock
        self._next_passthrough_warning: dict[str, float] = {}
        self._config = config
        self._key_cache: tuple[tuple[int, ...], bytes] | None = None
        self._http_client = http_client
        self._owned_client: httpx.AsyncClient | None = None
        self._owned_loop: asyncio.AbstractEventLoop | None = None
        self._wall_clock_ms = wall_clock_ms or (lambda: int(time.time() * 1000))
        self._uuid = uuid_factory
        self.counters = counters or Counters()
        self.breaker = CircuitBreaker(clock=clock)
        self.queue = EventQueue(
            self._send_event,
            size=256,
            timeout_seconds=1.0,
            counters=self.counters,
            senders=8,
        )

    @property
    def config(self) -> "AdapterConfig":
        if self._config is None:
            self._config = AdapterConfig.from_file(default_config_path())
        return self._config

    def _client(self) -> httpx.AsyncClient:
        if self._http_client is not None:
            return self._http_client
        loop = asyncio.get_running_loop()
        if self._owned_client is None or self._owned_loop is not loop:
            self._owned_client = httpx.AsyncClient(trust_env=False, timeout=1.0)
            self._owned_loop = loop
        return self._owned_client

    @staticmethod
    def _key_version(st: os.stat_result) -> tuple[int, ...]:
        # Include ctime so access-permission changes invalidate a cached read too.
        return st.st_dev, st.st_ino, st.st_mtime_ns, st.st_size, st.st_ctime_ns

    def _read_key(self) -> bytes:
        path = self.config.key_file
        version = self._key_version(os.stat(path))
        cached = self._key_cache
        if cached is not None and cached[0] == version:
            return cached[1]
        self._key_cache = None
        with open(path, "rb") as handle:
            # Fingerprint the actual open file, not the path before a possible rename.
            opened = self._key_version(os.fstat(handle.fileno()))
            key = handle.read()
            stable = opened == self._key_version(os.fstat(handle.fileno()))
        if key.endswith(b"\n"):
            key = key[:-1]
        if not key:
            raise ServiceFault("empty HMAC key file")
        if stable:
            self._key_cache = (opened, key)
        return key

    def _signed_headers(self, path: str, body: bytes) -> dict[str, str]:
        timestamp = self._wall_clock_ms()
        return {
            "content-type": "application/json",
            "x-router-contract": WIRE_VERSION,
            "x-router-ts": str(timestamp),
            "x-router-sig": sign(self._read_key(), timestamp, "POST", path, body),
        }

    async def _send_event(self, path: str, payload: Mapping[str, Any]) -> None:
        body = json.dumps(payload, separators=(",", ":"), ensure_ascii=False).encode(
            "utf-8"
        )
        response = await self._client().post(
            self.config.service_url.rstrip("/") + path,
            content=body,
            headers=self._signed_headers(path, body),
            timeout=1.0,
        )
        if response.status_code != 204:
            raise ServiceFault(f"event endpoint returned {response.status_code}")

    async def _post_route(self, payload: Mapping[str, Any]) -> object:
        path = "/v1/route"
        body = json.dumps(payload, separators=(",", ":"), ensure_ascii=False).encode(
            "utf-8"
        )
        async with asyncio.timeout(0.420):
            response = await self._client().post(
                self.config.service_url.rstrip("/") + path,
                content=body,
                headers=self._signed_headers(path, body),
                timeout=0.420,
            )
        if response.status_code != 200:
            raise RouteStatus(response.status_code)
        return response.json()

    async def drain(self) -> None:
        """Await queued outcome and attempt events. Used by tests and shutdown."""
        await self.queue.drain()

    async def aclose(self) -> None:
        await self.queue.aclose()
        if self._owned_client is not None:
            await self._owned_client.aclose()
            self._owned_client = None
            self._owned_loop = None

    # -- request data helpers ------------------------------------------------

    def _request_headers(self, data: Mapping[str, Any]) -> Mapping[str, Any]:
        for key in ("litellm_metadata", "proxy_server_request"):
            bucket = data.get(key)
            if isinstance(bucket, Mapping):
                headers = bucket.get("headers")
                if isinstance(headers, Mapping):
                    return headers
        return {}

    @staticmethod
    def _header(headers: Mapping[str, Any], name: str) -> str | None:
        wanted = name.lower()
        for key, value in headers.items():
            if (
                isinstance(key, str)
                and key.lower() == wanted
                and isinstance(value, str)
                and value
            ):
                return value
        return None

    def _session_and_child(self, data: Mapping[str, Any]) -> tuple[str | None, str]:
        headers = self._request_headers(data)
        session = self._header(headers, "x-claude-code-session-id")
        child = self._header(headers, "x-claude-code-agent-id")
        if session is not None or child is not None:
            return session, child or "main"

        session = _litellm_scope_id(data.get("litellm_session_id"))
        if session is None:
            return None, "main"
        metadata = data.get("litellm_metadata")
        raw_child = (
            metadata.get(_LITELLM_CHILD_SESSION_KEY)
            if isinstance(metadata, Mapping)
            else None
        )
        if raw_child is None or raw_child == "":
            return session, "main"
        child = _litellm_scope_id(raw_child)
        # Contract §3 reserves main for an absent or empty fallback child.
        if child is None or child == "main":
            return None, "main"
        return session, child

    def _identity(self, token: Any, data: Mapping[str, Any]) -> dict[str, Any]:
        metadata = getattr(token, "metadata", None)
        if isinstance(metadata, Mapping) and "tenant_id" in metadata:
            tenant = metadata["tenant_id"]
        elif metadata is None or isinstance(metadata, Mapping):
            tenant = self.config.default_tenant
        else:
            tenant = None
        team_id = getattr(token, "team_id", None)
        if team_id is not None and _litellm_scope_id(team_id) is None:
            raise ValueError("Invalid team ID")
        group = team_id if team_id is not None else self.config.default_group or ""
        principal = getattr(token, "user_id", None)
        if not all(isinstance(value, str) and value for value in (tenant, principal)):
            raise TypeError("tenant and principal are required")
        session, child = self._session_and_child(data)
        return {
            "tenant": tenant,
            "group": group,
            "principal": principal,
            "session": session,
            "child": child,
        }

    # -- hooks ---------------------------------------------------------------

    @staticmethod
    def _without_client_headers(
        headers: Mapping[str, Any], *, configured: Mapping[str, Any] | None = None
    ) -> dict[str, Any]:
        trusted = {
            name.lower(): value
            for name, value in (configured or {}).items()
            if isinstance(name, str)
        }
        cleaned = {}
        for name, value in headers.items():
            lower = name.lower() if isinstance(name, str) else ""
            if lower in {"authorization", "x-api-key"} and (
                lower not in trusted or trusted[lower] != value
            ):
                continue
            if lower == "anthropic-beta" and isinstance(value, (str, list)):
                items = [value] if isinstance(value, str) else value
                betas = [
                    beta.strip()
                    for item in items
                    if isinstance(item, str)
                    for beta in item.split(",")
                ]
                if "oauth-2025-04-20" in betas:
                    value = ",".join(
                        beta for beta in betas if beta and beta != "oauth-2025-04-20"
                    )
                    if not value:
                        continue
            cleaned[name] = value
        return cleaned

    async def async_pre_call_deployment_hook(
        self, kwargs: Mapping[str, Any], call_type: Any
    ) -> dict[str, Any] | None:
        request = kwargs.get("proxy_server_request")
        if call_type != "anthropic_messages" or not isinstance(request, Mapping):
            return None
        from litellm.proxy import proxy_server

        # LiteLLM replaces model_info on each hop. Resolve the original
        # deployment because client credentials can give the hop a derived ID.
        info = kwargs.get("model_info")
        deployment = None
        if isinstance(info, Mapping):
            deployment_id = info.get("original_model_id") or info.get("id")
            if isinstance(deployment_id, str) and proxy_server.llm_router is not None:
                try:
                    deployment = proxy_server.llm_router.registry().deployment(
                        deployment_id
                    )
                except (AttributeError, TypeError):
                    # An unrecognized registry must not stop alias passthrough or allow client credentials.
                    pass
        # An opt-in or a configured key belongs to the configured destination,
        # not to a request that supplies a different base URL.
        same_upstream = (
            deployment is not None
            and kwargs.get("model") == deployment.litellm_params.model
            and kwargs.get("api_base") == deployment.litellm_params.api_base
            and kwargs.get("base_url") is None
        )
        if (
            deployment is not None
            and same_upstream
            and getattr(deployment.model_info, "client_credential", None) == "anthropic"
        ):
            return None
        result = dict(kwargs)
        if isinstance(headers := kwargs.get("headers"), Mapping):
            result["headers"] = self._without_client_headers(headers)
        if isinstance(extra := kwargs.get("extra_headers"), Mapping):
            configured = (
                getattr(deployment.litellm_params, "extra_headers", None)
                if deployment is not None and same_upstream
                else None
            )
            result["extra_headers"] = self._without_client_headers(
                extra,
                configured=configured if isinstance(configured, Mapping) else None,
            )

        def clean_entry(entry: Any) -> Any:
            if isinstance(entry, Mapping) and isinstance(
                extra := entry.get("extra_headers"), Mapping
            ):
                return {**entry, "extra_headers": self._without_client_headers(extra)}
            return entry

        scoped = kwargs.get("provider_specific_header")
        if isinstance(scoped, Mapping):
            result["provider_specific_header"] = clean_entry(scoped)
        elif isinstance(scoped, list):
            result["provider_specific_header"] = [
                clean_entry(entry) for entry in scoped
            ]
        elif isinstance(scoped, tuple):
            result["provider_specific_header"] = tuple(
                clean_entry(entry) for entry in scoped
            )

        result.pop("api_key", None)
        # A forwarded key takes precedence in the router's merge. Restore
        # the configured key only when the request uses its destination.
        if (
            deployment is not None
            and same_upstream
            and deployment.litellm_params.api_key is not None
        ):
            result["api_key"] = deployment.litellm_params.api_key
        return result

    async def async_pre_call_hook(
        self,
        user_api_key_dict: Any,
        cache: Any,
        data: dict[str, Any],
        call_type: Any,
    ) -> dict[str, Any]:
        try:
            return await self._pre_call(user_api_key_dict, data, call_type)
        except Exception:  # noqa: BLE001 - contract §4: never raise out of the hook
            return self._passthrough(data, "hook_error")

    async def _pre_call(
        self, token: Any, data: dict[str, Any], call_type: Any
    ) -> dict[str, Any]:
        if call_type != "anthropic_messages":
            return data
        model = data.get("model")
        if not isinstance(model, str):
            return data
        try:
            routed = self.config.routes_alias(model)
        except FileNotFoundError:
            # With no config file, retain the legacy bypass and unsupported-version accounting.
            routed = model.startswith("router/")
        if not routed:
            return data
        if _LITELLM_VERSION is None:
            # The version warning is emitted once at module load.
            self.counters.inc("unsupported_litellm_version")
            self.counters.inc("unverified_alias_passthrough")
            return data
        if not self._has_compatible_surface():
            self._warn_litellm_once(
                "surface",
                "LiteLLM routing surface is unverified; router decisions disabled",
            )
            self.counters.inc("unsupported_litellm_surface")
            self.counters.inc("unverified_alias_passthrough")
            return data
        if _LITELLM_VERSION > _LATEST_TESTED_LITELLM_VERSION:
            self._warn_litellm_once(
                "newer",
                "LiteLLM %s is newer than the conformance pin %s; routing enabled",
                _LITELLM_VERSION,
                _LATEST_TESTED_LITELLM_VERSION,
            )

        try:
            identity = self._identity(token, data)
            team = None
            if getattr(token, "team_id", None) is not None:
                team = await self._load_team(token)
                if team is None:
                    raise ValueError("Missing authenticated team")
            if team is None and data.get("user_config") is not None:
                raise ValueError(
                    "Cannot verify targets against a request-specific router"
                )
            allowed_models = (
                list(team.models) if team is not None else await self._key_models(token)
            )
            request = project_request(data)
            if identity["session"]:
                groups = self._effort_beta_models(data, token, allowed_models)
                if groups:
                    request["effort_beta_models"] = groups
        except Exception:  # noqa: BLE001 - no decision can be made; serve the alias default
            return self._passthrough(data, "route_precondition_error")

        attempt_id = self._uuid()
        call_id = data.get("litellm_call_id")
        payload = {
            "attempt_id": attempt_id,
            "call_id": call_id if isinstance(call_id, str) else None,
            "protocol": "anthropic-messages",
            "requested_model": model,
            "identity": identity,
            "allowed_models": allowed_models,
            "request": request,
        }

        generation = self.breaker.allow()
        if generation is None:
            return self._passthrough(data, "breaker_open")

        try:
            reply = validate_route_reply(await self._post_route(payload))
        except asyncio.CancelledError:
            self.breaker.release(generation)
            raise
        except (TimeoutError, httpx.TimeoutException):
            self.breaker.record_failure(generation)
            return self._passthrough(data, "route_timeout")
        except httpx.TransportError:
            self.breaker.record_failure(generation)
            return self._passthrough(data, "route_error")
        except RouteStatus as fault:
            if 500 <= fault.status < 600:
                self.breaker.record_failure(generation)
            else:
                self.breaker.record_success(generation)
            return self._passthrough(data, "route_error")
        except Exception:  # noqa: BLE001 - a local or reply-shape fault is not a transport failure
            self.breaker.release(generation)
            return self._passthrough(data, "route_error")
        self.breaker.record_success(generation)

        try:
            guard, remove_stream_options = await self._guard(
                data, reply, token, team, request.get("effort_beta_models", ())
            )
        except Exception:  # noqa: BLE001 - rollback an unexpected guard fault
            self._enqueue_outcome(self._apply_rejected(reply, None))
            return self._passthrough(data, "guard_fault")

        if guard is not None:
            self._enqueue_outcome(self._apply_rejected(reply, guard))
            self.counters.inc("apply_rejected")
            self._warn_passthrough("apply_rejected")
            return data

        try:
            result = self._apply(data, reply, model, attempt_id, remove_stream_options)
        except Exception:  # noqa: BLE001 - contract §4: original data intact, one outcome
            self._enqueue_outcome(self._apply_rejected(reply, None))
            return self._passthrough(data, "apply_fault")
        return result

    def _passthrough(self, data: dict[str, Any], reason: str) -> dict[str, Any]:
        self.counters.inc(reason)
        self.counters.inc("unverified_alias_passthrough")
        self._warn_passthrough(reason)
        return data

    def _warn_passthrough(self, reason: str) -> None:
        now = self._clock()
        deadline = self._next_passthrough_warning.get(reason)
        if deadline is not None and now < deadline:
            return
        self._next_passthrough_warning[reason] = now + _PASSTHROUGH_WARNING_SECONDS
        try:
            _PROXY_LOGGER.warning("Router alias passthrough: %s", reason)
        except Exception:  # noqa: BLE001 - a logging handler must not break passthrough
            pass

    def _warn_litellm_once(self, reason: str, message: str, *args: object) -> None:
        if reason not in self._warned_litellm:
            self._warned_litellm.add(reason)
            _warn_litellm(message, *args)

    def _has_compatible_surface(self) -> bool:
        # The router and configured callbacks are not available at callback import time.
        try:
            from litellm.integrations.custom_guardrail import CustomGuardrail
            from litellm.proxy import proxy_server as proxy
            from litellm.proxy.utils import ProxyLogging

            if not _required_litellm_symbols():
                return False
            router = proxy.llm_router
            if _router_defaults_replay(router) is None:
                return False
            registry = router.registry()
            inspect.signature(registry.deployment).bind("deployment-id")
            inspect.signature(registry.deployments).bind(
                model_name="alias", team_id=None
            )
            if not all(
                isinstance(flag, bool)
                for flag in (self.message_logging, self.turn_off_message_logging)
            ):
                return False

            caps = ProxyLogging.callback_capabilities()
            # v1.109.0: proxy/utils.py:3239–3287,3317–3324. v1.113.4:
            # custom_logger_v2/planner.py:64–76 and dispatcher.py:175–198.
            if not any(
                callable(getattr(ProxyLogging, name, None))
                for name in ("_dispatch_pre_call", "_run_parallel_pre_call_guardrails")
            ):
                return False

            for callback in caps.resolved_callbacks:
                if callback is self:
                    return True
                if callback is proxy.model_max_budget_limiter:
                    continue
                if isinstance(callback, CustomGuardrail) or (
                    type(callback).async_pre_call_hook
                    is not CustomLogger.async_pre_call_hook
                ):
                    return False
        except Exception:  # noqa: BLE001 - an unrecognized integration never routes
            return False
        return False

    async def _load_team(self, token: Any) -> Any:
        # Contract §5.1: the route request carries the team's model list; §4 check 2 loads the
        # authoritative team object itself and rejects the reply when the lookup fails.
        from litellm.proxy.auth.auth_checks import get_team_object

        team_id = getattr(token, "team_id", None)
        if not isinstance(team_id, str) or not team_id:
            raise TypeError("team_id is required")
        from litellm.proxy import proxy_server as context

        return await get_team_object(
            team_id=team_id,
            prisma_client=context.prisma_client,
            user_api_key_cache=context.user_api_key_cache,
            proxy_logging_obj=context.proxy_logging_obj,
            parent_otel_span=token.parent_otel_span,
        )

    @staticmethod
    def _key_alias_changes_target(name: str, token: Any) -> bool:
        from litellm.proxy.auth.auth_checks import key_model_aliases_for_auth_check

        aliases = key_model_aliases_for_auth_check(token) or {}
        # LiteLLM applies key aliases before the adapter. A rewritten target is literal.
        return aliases.get(name, name) != name

    @staticmethod
    async def _key_models(token: Any) -> list[str]:
        from litellm.proxy import proxy_server as context
        from litellm.proxy._types import ModelAccessDeniedProxyException
        from litellm.proxy.auth.auth_checks import can_key_call_model

        router = context.llm_router
        if router is None:
            raise ValueError("Missing LiteLLM registry")
        allowed = []
        for name in dict.fromkeys(router.registry().names(team_id=None)):
            if RouterAdapter._key_alias_changes_target(name, token):
                continue
            try:
                await can_key_call_model(
                    name, context.llm_model_list, token, router, context.prisma_client
                )
            except ModelAccessDeniedProxyException:
                continue
            allowed.append(name)
        return allowed

    @staticmethod
    async def _check_teamless_model(group: str, token: Any, router: Any) -> Any:
        from litellm.proxy import proxy_server as context
        from litellm.proxy.auth.auth_checks import (
            can_agent_call_model,
            can_key_call_model,
            can_user_call_model,
            get_user_object,
            key_model_aliases_for_auth_check,
        )
        from litellm.types.proxy.auth.auth_checks import UserNotFoundError

        if RouterAdapter._key_alias_changes_target(group, token):
            raise ValueError("Key alias changes the literal target")
        # The resolved-model helper skips key checks for config-backed tokens.
        await can_key_call_model(
            group, context.llm_model_list, token, router, context.prisma_client
        )
        await can_agent_call_model(
            group,
            token,
            router,
            context.prisma_client,
            context.user_api_key_cache,
            context.proxy_logging_obj,
        )
        # Without a LiteLLM user store, trusted auth must express access in the key model list.
        if context.prisma_client is None:
            return None
        try:
            user = await get_user_object(
                user_id=token.user_id,
                prisma_client=context.prisma_client,
                user_api_key_cache=context.user_api_key_cache,
                user_id_upsert=False,
                parent_otel_span=token.parent_otel_span,
                proxy_logging_obj=context.proxy_logging_obj,
            )
        except UserNotFoundError:
            return None
        await can_user_call_model(
            group, router, user, key_model_aliases_for_auth_check(token)
        )
        return user

    @staticmethod
    async def _verified_budget_spend(counter: str, recorded: float) -> float:
        from litellm.proxy.proxy_server import (
            _authoritative_floor_spend,
            _fail_closed_budget_enforcement,
            _read_spend_counter_estimate,
        )

        current, verified = await _read_spend_counter_estimate(counter, recorded)
        if not math.isfinite(current) or not math.isfinite(recorded):
            raise ValueError("Invalid spend")
        if not verified or current < recorded or _fail_closed_budget_enforcement():
            floor = await _authoritative_floor_spend(counter)
            if floor is None:
                raise ValueError("Cannot verify capped caller spend")
            if not math.isfinite(floor):
                raise ValueError("Invalid spend floor")
            # Recorded spend is a staleness signal, not a floor after a verified reset.
            current = max(current, floor)
        return current

    @staticmethod
    async def _check_teamless_budget(token: Any, user: Any) -> bool:
        user_caps = [
            cap
            for cap in (token.user_max_budget, getattr(user, "max_budget", None))
            if cap is not None
        ]
        for cap, kind, entity, recorded in (
            (token.max_budget, "key", token.token, token.spend or 0.0),
            (
                min(user_caps) if user_caps else None,
                "user",
                token.user_id,
                max(token.user_spend or 0.0, getattr(user, "spend", None) or 0.0),
            ),
        ):
            if cap is None:
                continue
            if not math.isfinite(cap) or not isinstance(entity, str) or not entity:
                return False
            if (
                await RouterAdapter._verified_budget_spend(
                    f"spend:{kind}:{entity}", recorded
                )
                >= cap
            ):
                return False
        return True

    @staticmethod
    def _effort_beta_models(
        data: Mapping[str, Any], token: Any, groups: list[str]
    ) -> list[str]:
        # Only native first-party Anthropic dispatch is verified at the pin.
        from litellm.llms.anthropic.common_utils import AnthropicModelInfo
        from litellm.proxy import proxy_server

        if (
            "thinking" in data
            and data["thinking"].get("type") != "adaptive"
            or data.get("reasoning_effort") is not None
            or data.get("custom_llm_provider") not in (None, "anthropic")
            or any(
                data.get(key) is not None
                for key in (
                    "user_config",
                    "api_base",
                    "base_url",
                    "litellm_credential_name",
                )
            )
            or any("output_config" in message for message in data["messages"])
        ):
            return []
        router = proxy_server.llm_router
        if router is None:
            return []
        team_id = getattr(token, "team_id", None)
        try:
            defaults = _router_defaults(router)
            # Request headers replace configured headers at the pinned router.
            # Do not create them if doing so would drop per-hop configuration.
            creates_headers = data.get("headers") is None
            if defaults is None or (
                creates_headers
                and bool(defaults.get("headers"))
                or (default_thinking := defaults.get("thinking")) is not None
                and not _adaptive_effort_thinking(default_thinking)
                or defaults.get("reasoning_effort") is not None
                or defaults.get("custom_llm_provider") not in (None, "anthropic")
                or any(
                    defaults.get(key) is not None
                    for key in (
                        "api_base",
                        "base_url",
                        "litellm_credential_name",
                        "additional_drop_params",
                    )
                )
            ):
                return []
            registry = router.registry()
            if "*" in groups:
                groups = registry.names(team_id=team_id)
            eligible = []
            for group in dict.fromkeys(groups):
                deployments = registry.deployments(model_name=group, team_id=team_id)
                if deployments and all(
                    (params := deployment.get("litellm_params") or {}).get("model")
                    in _EFFORT_BETA_MODELS
                    and params.get("custom_llm_provider") in (None, "anthropic")
                    and (
                        (
                            (
                                (
                                    base := AnthropicModelInfo.get_api_base(
                                        params.get("api_base")
                                    )
                                )
                                is None
                                or base.rstrip("/") == "https://api.anthropic.com"
                            )
                            and params.get("base_url") is None
                        )
                        or (deployment.get("model_info") or {}).get(
                            "router_effort_beta"
                        )
                        is True
                    )
                    and (
                        (deployment_thinking := params.get("thinking")) is None
                        or _adaptive_effort_thinking(deployment_thinking)
                    )
                    and params.get("reasoning_effort") is None
                    and not (creates_headers and params.get("headers"))
                    # LiteLLM applies this override to top-level effort only.
                    and (deployment.get("model_info") or {}).get(
                        "reasoning_effort_levels"
                    )
                    is None
                    and not params.get("litellm_credential_name")
                    and not params.get("additional_drop_params")
                    for deployment in deployments
                ):
                    eligible.append(group)
            return eligible
        except (AttributeError, TypeError, ValueError):
            return []

    # -- guard ---------------------------------------------------------------

    async def _guard(
        self,
        data: Mapping[str, Any],
        reply: Mapping[str, Any],
        token: Any,
        team: Any,
        effort_beta_models: Collection[str] = (),
    ) -> tuple[int | None, bool]:
        """Return the first failed check and whether to apply the local stream removal."""
        target = reply["model"]
        patch = reply["patch"]
        recovery = _is_recovery_patch(patch)
        remove_stream_options = False
        if target is not None:
            failed, remove_stream_options = await self._target_check(
                target, token, team, data, target, recovery
            )
            if failed is not None:
                return failed, False
        elif recovery and not self._alias_recovery_allowed(data, token):
            return 4, False
        if (target is None and patch and not recovery) or not all(
            valid_patch_op(op) and op["path"] != _STREAM_OPTIONS_REMOVE["path"]
            for op in patch
        ):
            return 5, False
        messages = data.get("messages", [])
        history = reply["history"]
        if not all(valid_history_op(messages, op) for op in history):
            return 6, False
        if (
            recovery or (target is None and _strips_thinking(history))
        ) and not _covers_all_thinking(messages, history):
            return 6, False
        controls = reply.get("effort_messages")
        if controls and (
            not isinstance(target, str)
            or target not in effort_beta_models
            or not _valid_effort_messages(controls, messages)
            or not all(_adaptive_effort_patch(op) for op in patch)
            or self._effort_beta_models(data, token, [target]) != [target]
        ):
            return 6, False
        if len(reply["fallbacks"]) > 1 or (target is None and reply["fallbacks"]):
            return 7, False
        for entry in reply["fallbacks"]:
            if not isinstance(target, str):
                return 7, False
            if (
                not isinstance(entry, Mapping)
                or set(entry) != {"model"}
                or not isinstance(entry.get("model"), str)
            ):
                return 7, False
            fallback = entry["model"]
            failed, remove_on_fallback = await self._target_check(
                fallback, token, team, data, target, recovery
            )
            if failed is not None:
                return 7, False
            if controls and (
                fallback not in effort_beta_models
                or self._effort_beta_models(data, token, [fallback]) != [fallback]
            ):
                return 7, False
            remove_stream_options |= remove_on_fallback
            identity = self._group_identity(target, getattr(token, "team_id", None))
            if (
                fallback == target
                or identity is None
                or self._group_identity(fallback, getattr(token, "team_id", None))
                != identity
            ):
                return 7, False
        return None, remove_stream_options

    async def _target_check(
        self,
        group: str,
        token: Any,
        team: Any,
        data: Mapping[str, Any],
        primary: str,
        recovery: bool,
    ) -> tuple[int | None, bool]:
        """Checks 1-4 for one candidate group (contract §4)."""
        from litellm.proxy import proxy_server as context

        router = context.llm_router
        if router is None:
            return 1, False

        # 1. The group exists in the router and every deployment is a router target.
        try:
            deployments = router.registry().deployments(
                model_name=group, team_id=getattr(token, "team_id", None)
            )
        except Exception:  # noqa: BLE001 - an unreadable model list grants nothing
            return 1, False
        if not deployments or not all(
            (deployment.get("model_info") or {}).get("router_target") is True
            for deployment in deployments
        ):
            return 1, False

        # 2. Caller access. A present team was already loaded authoritatively;
        # teamless callers need independent key, agent, and standalone user checks.
        user = None
        try:
            from litellm.proxy.auth.auth_checks import (
                can_key_call_resolved_model,
                can_team_access_model,
                check_team_member_model_access,
                key_model_aliases_for_auth_check,
            )

            if team is None:
                user = await self._check_teamless_model(group, token, router)
            else:
                aliases = key_model_aliases_for_auth_check(token)
                if team.blocked:
                    return 2, False
                await can_team_access_model(
                    group,
                    team,
                    router,
                    token.team_model_aliases,
                    aliases,
                    context.prisma_client,
                )
                await check_team_member_model_access(
                    group,
                    team,
                    token,
                    router,
                    context.prisma_client,
                    context.user_api_key_cache,
                    context.proxy_logging_obj,
                    key_model_aliases=aliases,
                )
            await can_key_call_resolved_model(
                group, context.llm_model_list, token, router
            )
        except Exception:  # noqa: BLE001 - denial or unavailable lookup both reject
            return 2, False

        # 3. Key/user budgets and the applicable team-member cap. Failed lookups reject.
        try:
            from litellm.proxy.auth.auth_checks import is_model_cost_zero
            from litellm.proxy.auth.fallback_budget import (
                is_token_within_budget_for_model,
            )
            from litellm.proxy.auth.user_api_key_auth import (
                _load_team_member_default_model_budget,
            )

            if team is not None:
                # Recheck effective auth data rather than treating a missing token field as no cap.
                # The pinned loader verifies the member override first, then the team default.
                verified = token.model_copy(
                    update={"team_member_model_max_budget": None}
                )
                await _load_team_member_default_model_budget(
                    verified,
                    team,
                    context.prisma_client,
                    context.user_api_key_cache,
                    skip_budget_checks=False,
                    proxy_logging_obj=context.proxy_logging_obj,
                )
                cap = token.team_member_model_max_budget
                if (cap or {}) != (verified.team_member_model_max_budget or {}):
                    return 3, False
                if cap and context.model_max_budget_limiter is None:
                    return 3, False
            elif not is_model_cost_zero(group, router):
                if not await self._check_teamless_budget(token, user):
                    return 3, False
            within = await is_token_within_budget_for_model(
                model=group,
                valid_token=token,
                llm_router=router,
                team_member_model_budget_limiter=context.model_max_budget_limiter,
            )
        except Exception:  # noqa: BLE001 - unavailable cap lookup rejects
            return 3, False
        if not within:
            return 3, False

        # 4. Conditional stream_options support, recovery, and guardrail coverage.
        try:
            from litellm.proxy.common_request_processing import (
                model_deployments_support_stream_options,
            )

            # LiteLLM v1.109.0 common_request_processing.py:608–639,2583–2596,2643–2648
            # injects for the original model before the hook. Key presence includes explicit null.
            supports_stream_options = model_deployments_support_stream_options(
                group, router, getattr(token, "team_id", None)
            )
            if not supports_stream_options and self._stream_options_required(
                data, router, deployments
            ):
                return 4, False
            if recovery and not self._recovery_keeps_thinking_off(
                data, router, deployments
            ):
                return 4, False
            if not await self._guardrails_covered(
                data, group, primary, token, router, deployments
            ):
                return 4, False
        except Exception:  # noqa: BLE001 - unresolved guardrail sources or scope reject
            return 4, False
        return None, not supports_stream_options

    @staticmethod
    def _stream_options_required(
        data: Mapping[str, Any], router: Any, deployments: list[Any]
    ) -> bool:
        if "stream_options" in data:
            return True
        if "stream" in data and data["stream"] is not True:
            return False
        # Request keys override router defaults, which override deployment params.
        # LiteLLM v1.109.0: router_python_core.py:5198–5206,5489,6818–6833.
        defaults = _router_defaults(router)
        if defaults is None:
            return True
        # LiteLLM dispatches through the global router when connection keys
        # are present, before it looks at user_config (route_llm_request.py:822–843,
        # v1.109.0; :972–999, v1.113.4).
        has_user_config = data.get("user_config") is not None
        if has_user_config and "api_key" not in data and "api_base" not in data:
            return True
        for deployment in deployments:
            params = deployment["litellm_params"]
            stream = data.get("stream", defaults.get("stream", params.get("stream")))
            # The global-router exception applies only when the request is not
            # streaming. A named credential can fill omitted stream parameters.
            if has_user_config and (
                stream is True
                or any(
                    p.get("litellm_credential_name") is not None
                    for p in (data, defaults, params)
                )
            ):
                return True
            if stream is True and (
                defaults.get("stream_options") is not None
                or params.get("stream_options") is not None
            ):
                return True
        return False

    def _alias_recovery_allowed(self, data: Mapping[str, Any], token: Any) -> bool:
        from litellm.proxy import proxy_server as context

        router = context.llm_router
        if router is None:
            return False
        try:
            deployments = router.registry().deployments(
                model_name=data["model"], team_id=getattr(token, "team_id", None)
            )
            return self._recovery_keeps_thinking_off(data, router, deployments)
        except Exception:  # noqa: BLE001 - unknown recovery shaping rejects under check 4
            return False

    @staticmethod
    def _recovery_keeps_thinking_off(
        data: Mapping[str, Any], router: Any, deployments: list[Any] | None
    ) -> bool:
        from litellm.llms.anthropic.common_utils import AnthropicModelInfo
        from litellm.utils import get_bundled_model_cost_map

        def has_opaque_inputs(params: Mapping[str, Any]) -> bool:
            # Named credentials can supply model parameters after the repair
            # (v1.109.0 utils.py:768–789,2332–2347). Do not inspect their contents.
            return (
                params.get("litellm_credential_name") is not None
                or params.get("reasoning") is not None
                or bool(params.get("extra_body"))
            )

        def has_thinking_inputs(params: Mapping[str, Any]) -> bool:
            output_config = params.get("output_config")
            return (
                has_opaque_inputs(params)
                or params.get("thinking") is not None
                or params.get("reasoning_effort") is not None
                or (
                    output_config is not None
                    and (
                        not isinstance(output_config, Mapping)
                        or "effort" in output_config
                    )
                )
            )

        # A user_config dispatch uses another router (v1.109.0 route_llm_request.py:93–107,842–843).
        if (
            not deployments
            or data.get("user_config") is not None
            or has_opaque_inputs(data)
        ):
            return False
        defaults = _router_defaults(router)
        if defaults is None or has_thinking_inputs(defaults):
            return False
        # Native Messages translation can restore thinking from effort, and
        # omission itself can enable thinking (v1.109.0 common_utils.py:1117–1144;
        # v1.113.4 common_utils.py:1305–1318).
        for deployment in deployments:
            params = deployment["litellm_params"]
            model = params.get("model")
            configured_base = params.get("api_base")
            # Thinking evidence belongs to the configured destination.
            # Router and request kwargs overwrite deployment values on dispatch.
            if data.get(
                "api_base", defaults.get("api_base", configured_base)
            ) != configured_base or any(
                p.get("base_url") is not None for p in (data, defaults, params)
            ):
                return False
            if (
                not isinstance(model, str)
                or not model.startswith("anthropic/")
                or params.get("custom_llm_provider") not in (None, "anthropic")
                or has_thinking_inputs(params)
            ):
                return False
            name = model.removeprefix("anthropic/")
            # All native Claude 5 models in the v1.113.4 bundled map think by
            # default or always; v1.109.0 lacks flags for some of that family.
            if re.match(r"claude-[a-z]+-(?:5(?:[.-]|$)|latest$)", name):
                return False
            info = deployment.get("model_info") or {}
            bundled = get_bundled_model_cost_map().get(name, {})
            flags = ("thinking_always_on", "thinking_on_by_default")
            if any(
                info.get(flag) is True
                or bundled.get(flag) is True
                or AnthropicModelInfo.supports_model_capability(name, flag, "anthropic")
                for flag in flags
            ):
                return False
            # LiteLLM's capability helper returns False even for an unknown
            # model. For unlisted names, require explicit deployment evidence.
            if bundled.get("litellm_provider") != "anthropic" and not all(
                info.get(flag) is False for flag in flags
            ):
                return False
        return True

    @staticmethod
    async def _guardrails_covered(
        data: Mapping[str, Any],
        group: str,
        primary: str,
        token: Any,
        router: Any,
        deployments: Sequence[Mapping[str, Any]],
    ) -> bool:
        from litellm.constants import (
            BAGGAGE_MAPPED_TAGS_METADATA_KEY,
            ROUTING_REQUEST_TAGS_METADATA_KEY,
        )
        from litellm.integrations.custom_guardrail import (
            CustomGuardrail,
            guardrail_entry_names,
        )
        from litellm.proxy.guardrails.auto_router_compression import (
            _active_compression_guardrails,
            policy_for_model,
            suppressed_compression_guardrails,
        )
        from litellm.proxy.utils import (
            ProxyLogging,
            check_and_merge_model_level_guardrails,
        )
        from litellm.router_strategy.tag_based_routing import (
            baggage_stamp_for_serving_deployment,
            get_routing_tags_from_request_kwargs,
            get_tags_from_request_kwargs,
            tags_with_serving_deployment_tags,
        )
        from litellm.types.guardrails import GuardrailEventHooks

        if suppressed_compression_guardrails():
            return False
        # The proxy has already run alias pre-call pipelines. Their actions can
        # change policy inputs (e.g. tags) and suppress standalone callbacks.
        if any(
            (data.get(key) or {}).get("_guardrail_pipelines")
            for key in ("metadata", "litellm_metadata")
        ):
            return False

        callbacks = [
            cb
            for cb in ProxyLogging.callback_capabilities().resolved_callbacks
            if isinstance(cb, CustomGuardrail)
        ]
        registered = {cb.guardrail_name for cb in callbacks}

        def settings(request: Mapping[str, Any]) -> dict[str, str]:
            entry_lists = (
                (request["guardrails"],)
                if "guardrails" in request
                else tuple(
                    (request.get(key) or {}).get("guardrails") or []
                    for key in ("metadata", "litellm_metadata")
                )
            )
            result: dict[str, str] = {}
            configured: set[str] = set()
            for entries in entry_lists:
                if not isinstance(entries, list):
                    raise TypeError("Invalid guardrail list")
                for entry in entries:
                    names = guardrail_entry_names(entry)
                    if not names or any(
                        not name or name not in registered for name in names
                    ):
                        raise ValueError("Unresolved guardrail entry")
                    for name in names:
                        # LiteLLM's first settings entry wins over any bare name.
                        if isinstance(entry, dict) and name not in configured:
                            result[name] = json.dumps(
                                entry[name], sort_keys=True, allow_nan=False
                            )
                            configured.add(name)
                        else:
                            result.setdefault(name, "{}")
            return result

        # Check live selections before candidate replay can copy or merge them.
        existing = settings(data)
        candidate = await RouterAdapter._candidate_guardrail_request(
            data, group, token, router
        )
        candidate_metadata = candidate["litellm_metadata"]
        if candidate_metadata.get("_guardrail_pipelines"):
            return False
        compression = policy_for_model(
            llm_router=router,
            model_alias=group,
            request_kwargs=candidate,
            request_tags=get_routing_tags_from_request_kwargs(candidate),
        )
        if compression is not None and compression.model is not None:
            if not any(
                cb.guardrail_name == compression.model
                and cb in callbacks
                and cb.should_run_guardrail(data, GuardrailEventHooks.pre_call) is True
                for cb in _active_compression_guardrails()
            ):
                return False
            # Replay arm_pre_call's selection on the candidate only. Its
            # ContextVar writes must not change the live alias request.
            selected = candidate_metadata.get("guardrails") or []
            if compression.model not in selected:
                candidate_metadata["guardrails"] = [*selected, compression.model]
        required = settings(candidate)
        replay_defaults = _router_defaults_replay(router)
        if replay_defaults is None:
            return False

        def post_call_view(
            request: Mapping[str, Any], deployment: Mapping[str, Any]
        ) -> dict[str, Any]:
            params = deployment["litellm_params"]
            tags = params.get("tags")
            if tags is not None and (
                not isinstance(tags, (list, tuple))
                or not all(isinstance(tag, str) for tag in tags)
            ):
                raise TypeError("Unresolved deployment tags")
            # Messages uses litellm_metadata on the generic router path.
            # Match LiteLLM v1.109.0 router_python_core.py:5377–5399.
            metadata = dict(request.get("litellm_metadata") or {})
            metadata.setdefault(
                ROUTING_REQUEST_TAGS_METADATA_KEY,
                tuple(
                    get_tags_from_request_kwargs(
                        request, metadata_variable_name="litellm_metadata"
                    )
                ),
            )
            merged = tags_with_serving_deployment_tags(metadata, tags)
            if merged is not None:
                metadata["tags"] = list(merged)
            stamp = baggage_stamp_for_serving_deployment(metadata, tags)
            if stamp is not None:
                metadata[BAGGAGE_MAPPED_TAGS_METADATA_KEY] = stamp
            if credential := params.get("litellm_credential_name"):
                tag = f"Credential: {credential}"
                current = list(metadata.get("tags") or [])
                if tag not in current:
                    metadata["tags"] = [*current, tag]
            # The proxy re-merges deployment guardrails before response hooks.
            view = {
                **request,
                "litellm_metadata": metadata,
                "metadata": dict(request.get("metadata") or {}),
            }
            # Router defaults can overwrite the serving tags. LiteLLM applies
            # them after tags in router_python_core.py:5190–5209,5489 (v1.109.0).
            replay_defaults(view)
            return check_and_merge_model_level_guardrails(view, router)

        routed = {**data, "model": primary}
        routed_views = (
            (routed,) if group == primary else (routed, {**data, "model": group})
        )
        alias_deployments = router.registry().deployments(
            model_name=data["model"], team_id=getattr(token, "team_id", None)
        )
        if not alias_deployments:
            return False

        def post_cases(
            requests: Sequence[Mapping[str, Any]], members: Sequence[Mapping[str, Any]]
        ) -> list[tuple[dict[str, Any], dict[str, str]]]:
            cases = []
            for deployment in members:
                for request in requests:
                    view = post_call_view(request, deployment)
                    cases.append((view, settings(view)))
            return cases

        alias_posts = post_cases((data,), alias_deployments)
        target_posts = post_cases((candidate,), deployments)
        routed_posts = post_cases(routed_views, deployments)

        def post_setting(
            callback: CustomGuardrail, view: dict[str, Any], config: dict[str, str]
        ) -> str | None:
            if (
                callback.should_run_guardrail(view, GuardrailEventHooks.post_call)
                is True
            ):
                return config.get(callback.guardrail_name or "", "{}")
            return None

        request_hooks = (GuardrailEventHooks.pre_call, GuardrailEventHooks.during_call)
        for callback in callbacks:
            alias_coverage = {post_setting(callback, *case) for case in alias_posts}
            # Compare against whichever alias deployment would have served.
            if any(
                alias_coverage != {post_setting(callback, *case)}
                for case in routed_posts
            ):
                return False
            if any(
                (setting := post_setting(callback, *case)) is not None
                and alias_coverage != {setting}
                for case in target_posts
            ):
                return False

            name = callback.guardrail_name or ""
            for hook in (*request_hooks, GuardrailEventHooks.logging_only):
                before = callback.should_run_guardrail(data, hook) is True
                # Pre/during-call run once, before any fallback. Raw pre-call
                # scans use the alias snapshot, even after a rewrite.
                views = (routed,) if hook in request_hooks else routed_views
                if hook == GuardrailEventHooks.pre_call and callback.scan_raw_request:
                    views = (data,)
                after = all(
                    callback.should_run_guardrail(view, hook) is True for view in views
                )
                if before and not after:
                    return False
                if callback.should_run_guardrail(candidate, hook) is True and (
                    not (before and after)
                    or required.get(name, "{}") != existing.get(name, "{}")
                ):
                    return False
        return True

    @staticmethod
    async def _candidate_guardrail_request(
        data: Mapping[str, Any], group: str, token: Any, router: Any
    ) -> dict[str, Any]:
        from litellm.proxy.litellm_pre_call_utils import move_guardrails_to_metadata
        from litellm.proxy.utils import check_and_merge_model_level_guardrails

        # v1.109.0 snapshots the body before popping root policies/guardrails.
        # Applied-policy attribution cannot recover policies whose alias condition missed.
        snapshot = (data.get("proxy_server_request") or {}).get("body")
        if not isinstance(snapshot, Mapping):
            raise TypeError("Missing pre-policy request body")
        metadata = data.get("litellm_metadata") or {}
        candidate = {**data, "model": group}
        for field in ("guardrails", "policies", "guardrail_config"):
            candidate.pop(field, None)
            if field in snapshot:
                candidate[field] = copy.deepcopy(snapshot[field])
        for key in ("metadata", "litellm_metadata"):
            candidate[key] = {
                k: v
                for k, v in (data.get(key) or {}).items()
                if k
                not in {
                    "guardrails",
                    "applied_policies",
                    "policy_sources",
                    "_guardrail_pipelines",
                    "_pipeline_managed_guardrails",
                }
            }
        # LiteLLM stamps requester_metadata only when the original metadata bucket
        # is a dict. Otherwise this field isn't a trustworthy pre-merge snapshot.
        if isinstance(snapshot.get("metadata"), dict):
            original = metadata.get("requester_metadata")
            if not isinstance(original, Mapping):
                raise TypeError("Missing caller metadata snapshot")
            if "guardrails" in original:
                candidate["metadata"]["guardrails"] = copy.deepcopy(
                    original["guardrails"]
                )
        # The snapshot shares nested metadata with the proxy. In this bucket
        # only policy-added plain names are model-dependent; keeping them as
        # possible caller entries conservatively overestimates requirements.
        # Never seed from live `metadata`: it also contains alias deployment settings.
        if "guardrails" in metadata:
            candidate["litellm_metadata"]["guardrails"] = copy.deepcopy(
                metadata["guardrails"]
            )
        if "guardrail_config" in metadata:
            candidate["litellm_metadata"]["guardrail_config"] = copy.deepcopy(
                metadata["guardrail_config"]
            )
        candidate["litellm_metadata"]["user_api_key_team_id"] = getattr(
            token, "team_id", None
        )
        RouterAdapter._verify_policy_sources(candidate, token)
        await move_guardrails_to_metadata(candidate, "litellm_metadata", token)
        return check_and_merge_model_level_guardrails(
            candidate, router, trust_client_model_info=False
        )

    @staticmethod
    def _verify_policy_sources(candidate: dict[str, Any], token: Any) -> None:
        from litellm.proxy.litellm_pre_call_utils import _policy_match_tags
        from litellm.proxy.policy_engine.attachment_registry import (
            get_attachment_registry,
        )
        from litellm.proxy.policy_engine.policy_matcher import PolicyMatcher
        from litellm.proxy.policy_engine.policy_registry import (
            POLICY_VERSION_ID_PREFIX,
            get_policy_registry,
        )
        from litellm.types.proxy.policy_engine import PolicyMatchContext

        def names(value: Any) -> list[str]:
            if not isinstance(value, list) or not all(
                isinstance(name, str) and name for name in value
            ):
                raise ValueError("Invalid policy selection")
            return value

        def verify(name: str, policies: Mapping[str, Any]) -> None:
            seen: set[str] = set()
            while name:
                if name in seen or name not in policies:
                    raise ValueError("Unresolved policy")
                seen.add(name)
                name = policies[name].inherit

        # Pinned policy helpers silently skip missing policy names, versions and parents.
        registry = get_policy_registry()
        policies = registry.get_all_policies()
        for source in (token.metadata, token.team_metadata, token.project_metadata):
            if not source:
                continue
            if "guardrails" in source and not isinstance(source["guardrails"], list):
                raise TypeError("Invalid auth guardrails")
            for name in names(source.get("policies", [])):
                if not registry.is_initialized():
                    raise ValueError("Policy registry not initialized")
                verify(name, policies)

        selected = []
        versions = {}
        for name in names(candidate.get("policies", [])):
            if name.startswith(POLICY_VERSION_ID_PREFIX):
                policy_id = name.removeprefix(POLICY_VERSION_ID_PREFIX).strip()
                version = registry.get_policy_by_id_for_request(policy_id=policy_id)
                if version is None:
                    raise ValueError("Unresolved policy version")
                name, policy = version
                versions[name] = policy
            selected.append(name)
        effective = {**policies, **versions}
        context = PolicyMatchContext(
            model=candidate["model"],
            team_alias=token.team_alias,
            key_alias=token.key_alias,
            tags=_policy_match_tags(candidate, "litellm_metadata"),
        )
        selected.extend(
            attachment.policy
            for attachment in get_attachment_registry().get_all_attachments()
            if PolicyMatcher.scope_matches(attachment.to_policy_scope(), context)
        )
        if selected and not registry.is_initialized():
            raise ValueError("Policy registry not initialized")
        for name in selected:
            verify(name, effective)

    def _group_identity(
        self, group: str, team_id: str | None
    ) -> tuple[str, str] | None:
        # §4 check 7: every visible deployment must agree on the configured provider/domain pair.
        from litellm.proxy import proxy_server as context

        router = context.llm_router
        try:
            deployments = (
                router.registry().deployments(model_name=group, team_id=team_id)
                if router is not None
                else []
            )
        except Exception:  # noqa: BLE001
            return None
        identities = set()
        for deployment in deployments or []:
            info = deployment.get("model_info") or {}
            provider = info.get("provider")
            domain = info.get("domain")
            if not isinstance(provider, str) or not isinstance(domain, str):
                return None
            identities.add((provider, domain))
        if len(identities) != 1:
            return None
        return identities.pop()

    # -- apply ---------------------------------------------------------------

    def _apply(
        self,
        data: Mapping[str, Any],
        reply: Mapping[str, Any],
        requested_model: str,
        attempt_id: str,
        remove_stream_options: bool,
    ) -> dict[str, Any]:
        result = self._apply_history(data, reply)
        result = self._apply_patch(result, reply)
        if remove_stream_options:
            apply_patch(result, _STREAM_OPTIONS_REMOVE)
        if _is_recovery_patch(reply["patch"]):
            # LiteLLM also accepts this effort alias and can map it back to thinking.
            result.pop("reasoning_effort", None)
        if controls := reply.get("effort_messages"):
            messages = list(result["messages"])
            for entry in reversed(controls):
                messages.insert(
                    entry["before"],
                    {
                        "role": "system",
                        "content": [],
                        "output_config": {"effort": entry["effort"]},
                    },
                )
            result["messages"] = messages
            headers = {}
            betas = [_EFFORT_BETA]
            for name, value in (result.get("headers") or {}).items():
                if name.lower() == "anthropic-beta":
                    items = [value] if isinstance(value, str) else value
                    betas.extend(
                        beta
                        for item in items
                        for part in item.split(",")
                        if (beta := part.strip())
                    )
                else:
                    headers[name] = value
            headers["anthropic-beta"] = ",".join(dict.fromkeys(betas))
            result["headers"] = headers
        result = self._apply_route(result, reply)
        return self._write_metadata(result, reply, requested_model, attempt_id)

    def _apply_history(
        self, data: Mapping[str, Any], reply: Mapping[str, Any]
    ) -> dict[str, Any]:
        result = dict(data)
        if reply["history"]:
            messages = data.get("messages")
            if not isinstance(messages, list):
                raise TypeError("messages must be an array")
            result["messages"] = copy.deepcopy(messages)
            for op in reply["history"]:
                apply_history(result["messages"], op)
        return result

    def _apply_patch(
        self, data: Mapping[str, Any], reply: Mapping[str, Any]
    ) -> dict[str, Any]:
        if not reply["patch"]:
            return dict(data)
        result = dict(data)
        roots = {_pointer_tokens(op["path"])[0] for op in reply["patch"]}
        for root in roots:
            if root in data:
                result[root] = copy.deepcopy(data[root])
        for op in reply["patch"]:
            apply_patch(result, op)
        if _is_recovery_patch(reply["patch"]):
            # Recovery removals take precedence over ordinary effort operations (§7.3).
            for op in _RECOVERY_REMOVALS:
                apply_patch(result, op)
        return result

    def _apply_route(
        self, data: Mapping[str, Any], reply: Mapping[str, Any]
    ) -> dict[str, Any]:
        result = dict(data)
        if reply["model"] is not None:
            result["model"] = reply["model"]
        if (
            reply["model"] is not None
            or _is_recovery_patch(reply["patch"])
            or _strips_thinking(reply["history"])
        ):
            result["fallbacks"] = [
                {"model": entry["model"]} for entry in reply["fallbacks"]
            ]
            # None disables the router-level error-specific lists without changing the checked generic list.
            result["context_window_fallbacks"] = None
            result["content_policy_fallbacks"] = None
        # Preserve live spans by reference without the mutation/fallback of safe_deep_copy.
        for key in ("metadata", "litellm_metadata"):
            source = data.get(key) or {}
            span = source.get("litellm_parent_otel_span")
            result[key] = copy.deepcopy(source, {id(span): span})
        return result

    def _write_metadata(
        self,
        data: dict[str, Any],
        reply: Mapping[str, Any],
        requested_model: str,
        attempt_id: str,
    ) -> dict[str, Any]:
        bucket = data.get("litellm_metadata")
        if not isinstance(bucket, MutableMapping):
            bucket = {}
            data["litellm_metadata"] = bucket
        spend = bucket.get("spend_logs_metadata")
        spend = dict(spend) if isinstance(spend, Mapping) else {}
        spend.update(
            {
                "requested_model": requested_model,
                "decision_id": reply["decision_id"],
                "attempt_id": attempt_id,
            }
        )
        bucket["spend_logs_metadata"] = spend
        bucket[INTERNAL_KEY] = _AttemptStamp(
            reply["receipt"], reply["decision_id"], data.get("stream") is True
        )
        return data

    # -- outcome and attempt reporting ---------------------------------------

    def _enqueue_outcome(self, payload: Mapping[str, Any]) -> None:
        self.queue.put("/v1/outcome", payload)

    def _enqueue_attempt(self, payload: Mapping[str, Any]) -> None:
        self.queue.put("/v1/attempt", payload)

    @staticmethod
    def _apply_rejected(reply: Mapping[str, Any], check: int | None) -> dict[str, Any]:
        return {
            "receipt": reply["receipt"],
            "kind": "apply_rejected",
            "served": None,
            "status": None,
            "error_class": None,
            "usage": None,
            "ttft_ms": None,
            "output_fingerprint": None,
            "reject_check": check,
        }

    @staticmethod
    def _internal_metadata(metadata: object) -> _AttemptStamp | None:
        stamp = metadata.get(INTERNAL_KEY) if isinstance(metadata, Mapping) else None
        return stamp if isinstance(stamp, _AttemptStamp) else None

    @classmethod
    def _metadata_from_kwargs(
        cls, kwargs: Mapping[str, Any]
    ) -> Mapping[str, Any] | None:
        params = kwargs.get("litellm_params")
        if isinstance(params, Mapping):
            metadata = params.get("litellm_metadata")
            if isinstance(metadata, Mapping):
                return metadata
        for key in ("litellm_metadata", "metadata"):
            metadata = kwargs.get(key)
            if isinstance(metadata, Mapping):
                return metadata
        return None

    async def async_post_call_failure_deployment_hook(
        self,
        request_data: Mapping[str, Any],
        exception: Exception,
        call_type: Any,
        fallback_depth: int | None = None,
    ) -> None:
        try:
            metadata = (
                request_data.get("litellm_metadata")
                if isinstance(request_data, Mapping)
                else None
            )
            internal = self._internal_metadata(metadata)
            if internal is None:
                return
            model_info = request_data.get("model_info")
            model_id = model_info.get("id") if isinstance(model_info, Mapping) else None
            model_group = (
                metadata.get("model_group") if isinstance(metadata, Mapping) else None
            )
            if not isinstance(model_id, str) or not isinstance(model_group, str):
                self.counters.inc("attempt_unattributed")
                return
            status, error_class = classify_exception(exception)
            self._enqueue_attempt(
                {
                    "receipt": internal.receipt,
                    "model_group": model_group,
                    "model_id": model_id,
                    "fallback_depth": fallback_depth if fallback_depth == 1 else None,
                    "status": status,
                    "error_class": error_class,
                }
            )
            self.counters.inc("attempt_sent")
            if provider := self._configured_deployment_provider(model_info):
                if internal.failed_providers is None:
                    internal.failed_providers = {}
                internal.failed_providers.setdefault(model_id, provider)
        except Exception:  # noqa: BLE001
            self.counters.inc("hook_error")

    @staticmethod
    def _configured_deployment_provider(model_info: object) -> str | None:
        from litellm.litellm_core_utils.routing_common_utils import (
            provider_for_generic_call,
        )
        from litellm.proxy import proxy_server

        # The terminal exception carries the effective ID. A client-login
        # deployment's effective ID is not in the registry, but this hook's
        # router-stamped model_info retains the configured deployment ID.
        if not isinstance(model_info, Mapping):
            return None
        configured_id = model_info.get("original_model_id") or model_info.get("id")
        router = proxy_server.llm_router
        if not isinstance(configured_id, str) or router is None:
            return None
        deployment = router.registry().deployment(configured_id)
        if deployment is None:
            return None
        params = deployment.litellm_params
        return provider_for_generic_call(
            {
                "model": params.model,
                "custom_llm_provider": params.custom_llm_provider,
            }
        )

    async def async_post_call_failure_hook(
        self,
        request_data: Mapping[str, Any],
        original_exception: Exception,
        user_api_key_dict: Any,
        traceback_str: str | None = None,
    ) -> None:
        try:
            metadata = (
                request_data.get("litellm_metadata")
                if isinstance(request_data, Mapping)
                else None
            )
            internal = self._internal_metadata(metadata)
            if internal is None:
                return
            # A proxy-level failure may yield a guardrail replacement, not the
            # upstream response. Deployment failures alone do not invalidate fallback.
            if internal.streamed:
                internal.invalidate_stream()
            failed_id = getattr(original_exception, "failed_deployment_id", None)
            provider = (
                internal.failed_providers.get(failed_id)
                if isinstance(failed_id, str) and internal.failed_providers is not None
                else None
            )
            if (
                internal.opened
                or internal.terminal
                or not verified_pre_open_failure(original_exception, provider)
            ):
                self.counters.inc("failure_hook_unverified")
                return
            status, error_class = classify_exception(original_exception)
            self._enqueue_outcome(
                {
                    "receipt": internal.receipt,
                    "kind": "failure",
                    "served": None,
                    "status": status,
                    "error_class": error_class,
                    "usage": None,
                    "ttft_ms": None,
                    "output_fingerprint": None,
                    "reject_check": None,
                }
            )
            internal.terminal = True
            self.counters.inc("failure_outcome")
        except Exception:  # noqa: BLE001
            self.counters.inc("hook_error")
        return

    async def async_log_failure_event(
        self,
        kwargs: Mapping[str, Any],
        response_obj: object,
        start_time: Any,
        end_time: Any,
    ) -> None:
        # Diagnostics only: a fallback can recover this hop.
        self.counters.inc("failure_log_event")

    def _send_success(self, internal: _AttemptStamp, outcome: dict[str, Any]) -> None:
        self._enqueue_outcome(outcome)
        internal.terminal = True
        self.counters.inc("success_outcome")

    def _confirm_stream(self, internal: _AttemptStamp) -> None:
        # No await between the join and the terminal guard, in either callback order.
        if (
            internal.stream_state == "complete"
            and internal.stream_candidate is not None
            and not internal.terminal
        ):
            self._send_success(internal, internal.stream_candidate)
            internal.stream_candidate = None

    async def async_post_call_streaming_iterator_hook(
        self,
        user_api_key_dict: Any,
        response: AsyncIterable[Any],
        request_data: Mapping[str, Any],
    ) -> AsyncGenerator[Any, None]:
        try:
            internal = self._internal_metadata(request_data.get("litellm_metadata"))
            if (
                internal is None
                or not internal.streamed
                or internal.terminal
                or internal.stream_state != "pending"
                or not self.config.stream_success_groups
            ):
                internal = None
        except Exception:  # noqa: BLE001 - observation must not affect delivery
            self.counters.inc("hook_error")
            internal = None
        if internal is None:
            async for chunk in response:
                yield chunk
            return

        internal.stream_state = "observing"
        proof = _NativeStream()
        try:
            async for chunk in response:
                if internal.stream_state == "observing":
                    try:
                        proof.feed(chunk)
                    except Exception:  # noqa: BLE001 - decline proof, forward unchanged
                        internal.invalidate_stream()
                        proof.frame.clear()
                yield chunk
            # Only normal exhaustion, not the yield of a stop, proves completion.
            if (
                internal.stream_state == "observing"
                and proof.stopped
                and not proof.frame
            ):
                internal.stream_state = "complete"
                try:
                    self._confirm_stream(internal)
                except Exception:  # noqa: BLE001
                    self.counters.inc("hook_error")
        finally:
            if internal.stream_state == "observing":
                internal.invalidate_stream()

    async def async_log_success_event(
        self,
        kwargs: Mapping[str, Any],
        response_obj: object,
        start_time: Any,
        end_time: Any,
    ) -> None:
        try:
            metadata = self._metadata_from_kwargs(kwargs)
            internal = self._internal_metadata(metadata)
            if internal is None:
                return
            payload = kwargs.get("standard_logging_object")
            payload = payload if isinstance(payload, Mapping) else {}
            if internal.terminal:
                return
            streamed = (
                internal.streamed
                or bool(payload.get("stream"))
                or bool(kwargs.get("stream"))
            )
            if streamed:
                self.counters.inc("stream_success_logged")
                if (
                    not internal.streamed
                    or internal.stream_state == "invalid"
                    or internal.stream_candidate is not None
                    or payload.get("model_group")
                    not in self.config.stream_success_groups
                ):
                    return

            served = {
                "model_group": payload.get("model_group"),
                "model_id": payload.get("model_id"),
                "api_base": payload.get("api_base"),
            }
            if streamed:
                if not all(isinstance(v, str) and v.strip() for v in served.values()):
                    return
            elif not all(isinstance(v, str) for v in served.values()):
                served = None

            usage = None
            payload_metadata = payload.get("metadata")
            if isinstance(payload_metadata, Mapping):
                usage = _usage_from_object(payload_metadata.get("usage_object"))

            ttft_ms = None
            started = payload.get("startTime")
            completed = payload.get("completionStartTime")
            if (
                isinstance(started, (int, float))
                and isinstance(completed, (int, float))
                and completed >= started
            ):
                ttft_ms = round((completed - started) * 1000)

            from litellm.litellm_core_utils.redact_messages import (
                should_redact_message_logging,
            )

            fingerprint = None
            if (
                not self.turn_off_message_logging
                and self.message_logging
                and not should_redact_message_logging(dict(kwargs))
            ):
                fingerprint = output_fingerprint(response_obj)
            outcome = {
                "receipt": internal.receipt,
                "kind": "success",
                "served": served,
                "status": None,
                "error_class": None,
                "usage": usage,
                "ttft_ms": ttft_ms,
                "output_fingerprint": fingerprint,
                "reject_check": None,
            }
            if streamed:
                internal.stream_candidate = outcome
                self._confirm_stream(internal)
            else:
                self._send_success(internal, outcome)
        except Exception:  # noqa: BLE001
            self.counters.inc("hook_error")

    async def async_post_call_response_headers_hook(
        self,
        data: Mapping[str, Any],
        user_api_key_dict: Any,
        response: object,
        request_headers: Mapping[str, str] | None = None,
        litellm_call_info: Mapping[str, object] | None = None,
    ) -> dict[str, str] | None:
        try:
            metadata = (
                data.get("litellm_metadata") if isinstance(data, Mapping) else None
            )
            internal = self._internal_metadata(metadata)
            if internal is not None:
                if response is not None:
                    internal.opened = True
                return {"x-router-decision": internal.decision_id}
        except Exception:  # noqa: BLE001
            self.counters.inc("hook_error")
        return None


def _router_defaults(router: Any) -> dict[str, Any] | None:
    replay = _router_defaults_replay(router)
    if replay is None:
        return None
    defaults: dict[str, Any] = {}
    replay(defaults)
    return defaults


def _router_defaults_replay(router: Any) -> Callable[[dict[str, Any]], None] | None:
    legacy = getattr(router, "_update_kwargs_with_default_litellm_params", None)
    if callable(legacy):
        # v1.109.0: router_python_core.py:5190–5209,5489.
        if _binds(legacy, 1, "metadata_variable_name"):
            return partial(legacy, metadata_variable_name="litellm_metadata")
        return None
    try:
        from litellm.router_rust.invoke.shaping import (
            Shaping,
            update_kwargs_with_default_litellm_params,
        )
    except ImportError:
        return None
    # v1.113.4: router_rust/core.py:1785–1786; invoke/shaping.py:425–442,814.
    # Use the installed implementation: earlier Rust releases also had different precedence.
    shaping = getattr(router, "_shaping", None)
    if not isinstance(shaping, Shaping) or not _binds(
        update_kwargs_with_default_litellm_params, 2, "metadata_variable_name"
    ):
        return None
    return partial(
        update_kwargs_with_default_litellm_params,
        shaping,
        metadata_variable_name="litellm_metadata",
    )


def _binds(function: Any, positional: int, keywords: str = "") -> bool:
    try:
        inspect.signature(function).bind(
            *([None] * positional), **dict.fromkeys(keywords.split())
        )
    except (TypeError, ValueError):
        return False
    return True


def _instance_call(
    cls: type, name: str, args: int = 0, keywords: str = ""
) -> tuple[Any, int, str]:
    implicit_self = inspect.isfunction(inspect.getattr_static(cls, name))
    return getattr(cls, name), args + int(implicit_self), keywords


@cache
def _required_litellm_symbols() -> bool:
    try:
        return _check_litellm_symbols()
    except (ImportError, AttributeError):
        return False


def _check_litellm_symbols() -> bool:
    """Check the closed surface in docs/validation/litellm-range.md."""
    from litellm import constants
    from litellm.integrations.custom_guardrail import (
        CustomGuardrail,
        guardrail_entry_names,
    )
    from litellm.litellm_core_utils.redact_messages import should_redact_message_logging
    from litellm.litellm_core_utils.routing_common_utils import (
        provider_for_generic_call,
    )
    from litellm.llms.anthropic.common_utils import AnthropicModelInfo
    from litellm.llms.base_llm.chat.transformation import BaseLLMException
    from litellm.proxy._types import LiteLLM_TeamTable, UserAPIKeyAuth
    from litellm.proxy.auth import auth_checks
    from litellm.proxy.auth.fallback_budget import is_token_within_budget_for_model
    from litellm.proxy.auth.user_api_key_auth import (
        _load_team_member_default_model_budget,
    )
    from litellm.proxy.common_request_processing import (
        model_deployments_support_stream_options,
    )
    from litellm.proxy.guardrails import auto_router_compression as compression
    from litellm.proxy.litellm_pre_call_utils import (
        _policy_match_tags,
        move_guardrails_to_metadata,
    )
    from litellm.proxy.policy_engine.attachment_registry import (
        AttachmentRegistry,
        get_attachment_registry,
    )
    from litellm.proxy.policy_engine.policy_matcher import PolicyMatcher
    from litellm.proxy.policy_engine.policy_registry import (
        POLICY_VERSION_ID_PREFIX,
        PolicyRegistry,
        get_policy_registry,
    )
    from litellm.proxy.utils import check_and_merge_model_level_guardrails
    from litellm.router_strategy import tag_based_routing as tags
    from litellm.types.guardrails import GuardrailEventHooks
    from litellm.types.proxy.policy_engine import (
        Policy,
        PolicyAttachment,
        PolicyMatchContext,
    )
    from litellm.types.router import Deployment, LiteLLM_Params, ModelInfo
    from litellm.types.utils import StandardLoggingMetadata, StandardLoggingPayload
    from litellm.utils import get_bundled_model_cost_map

    calls = (
        (
            auth_checks.get_team_object,
            0,
            "team_id prisma_client user_api_key_cache proxy_logging_obj parent_otel_span",
        ),
        (auth_checks.key_model_aliases_for_auth_check, 1),
        (auth_checks.can_key_call_resolved_model, 4),
        (auth_checks.can_team_access_model, 6),
        (auth_checks.check_team_member_model_access, 7, "key_model_aliases"),
        (
            is_token_within_budget_for_model,
            0,
            "model valid_token llm_router team_member_model_budget_limiter",
        ),
        (
            _load_team_member_default_model_budget,
            4,
            "skip_budget_checks proxy_logging_obj",
        ),
        (model_deployments_support_stream_options, 3),
        (AnthropicModelInfo.supports_model_capability, 3),
        (get_bundled_model_cost_map, 0),
        (move_guardrails_to_metadata, 3),
        (_policy_match_tags, 2),
        (compression._active_compression_guardrails, 0),
        (
            compression.policy_for_model,
            0,
            "llm_router model_alias request_kwargs request_tags",
        ),
        (compression.suppressed_compression_guardrails, 0),
        (check_and_merge_model_level_guardrails, 2),
        (check_and_merge_model_level_guardrails, 2, "trust_client_model_info"),
        (get_attachment_registry, 0),
        (get_policy_registry, 0),
        (tags.baggage_stamp_for_serving_deployment, 2),
        (tags.get_routing_tags_from_request_kwargs, 1),
        (tags.get_tags_from_request_kwargs, 1, "metadata_variable_name"),
        (tags.tags_with_serving_deployment_tags, 2),
        (guardrail_entry_names, 1),
        (provider_for_generic_call, 1),
        (should_redact_message_logging, 1),
        (PolicyMatchContext, 0, "model team_alias key_alias tags"),
        _instance_call(AttachmentRegistry, "get_all_attachments"),
        _instance_call(PolicyRegistry, "get_all_policies"),
        _instance_call(
            PolicyRegistry, "get_policy_by_id_for_request", keywords="policy_id"
        ),
        _instance_call(PolicyRegistry, "is_initialized"),
        (PolicyMatcher.scope_matches, 2),
        _instance_call(PolicyAttachment, "to_policy_scope"),
        _instance_call(CustomGuardrail, "should_run_guardrail", 2),
        _instance_call(UserAPIKeyAuth, "model_copy", keywords="update"),
    )
    required_constants = (
        constants.BAGGAGE_MAPPED_TAGS_METADATA_KEY,
        constants.ROUTING_REQUEST_TAGS_METADATA_KEY,
        constants.REDACTED_BY_LITELLM,
        POLICY_VERSION_ID_PREFIX,
    )
    logging_fields = (
        "model_group model_id api_base startTime completionStartTime stream metadata"
    )
    auth_fields = (
        "metadata team_id user_id parent_otel_span team_model_aliases "
        "team_member_model_max_budget team_metadata project_metadata team_alias key_alias"
    )
    params_fields = (
        "model api_base api_key custom_llm_provider tags litellm_credential_name"
    )
    info_extras = "client_credential router_target original_model_id provider domain"
    return (
        constants.COMPLEXITY_ROUTER_CHILD_SESSION_ID_METADATA_KEY
        == _LITELLM_CHILD_SESSION_KEY
        and all(isinstance(value, str) and value for value in required_constants)
        and isinstance(BaseLLMException, type)
        and all(_binds(*call) for call in calls)
        and {"litellm_params", "model_info"} <= Deployment.model_fields.keys()
        and set(params_fields.split()) <= LiteLLM_Params.model_fields.keys()
        # The pins declare extra='allow' for credential headers and operator model_info keys.
        and (
            "extra_headers" in LiteLLM_Params.model_fields
            or LiteLLM_Params.model_config.get("extra") == "allow"
        )
        and "id" in ModelInfo.model_fields
        and (
            set(info_extras.split()) <= ModelInfo.model_fields.keys()
            or ModelInfo.model_config.get("extra") == "allow"
        )
        and {"models", "blocked"} <= LiteLLM_TeamTable.model_fields.keys()
        and {"pre_call", "during_call", "post_call", "logging_only"}
        <= GuardrailEventHooks.__members__.keys()
        and "inherit" in Policy.model_fields
        and "policy" in PolicyAttachment.model_fields
        and set(auth_fields.split()) <= UserAPIKeyAuth.model_fields.keys()
        and set(logging_fields.split()) <= StandardLoggingPayload.__annotations__.keys()
        and "usage_object" in StandardLoggingMetadata.__annotations__
        and all(
            callable(getattr(CustomLogger, hook, None))
            for hook in (
                "async_pre_call_hook",
                "async_pre_call_deployment_hook",
                "async_post_call_failure_deployment_hook",
                "async_log_failure_event",
                "async_log_success_event",
                "async_post_call_streaming_iterator_hook",
                "async_post_call_failure_hook",
                "async_post_call_response_headers_hook",
            )
        )
    )


def _warn_litellm(message: str, *args: object) -> None:
    try:
        _PROXY_LOGGER.warning(message, *args)
    except Exception:  # noqa: BLE001 - a logging handler must not prevent startup or routing
        pass


def _check_litellm_version() -> Version | None:
    installed = "unknown"
    try:
        installed = package_metadata.version("litellm")
        parsed = Version(installed)
    except (package_metadata.PackageNotFoundError, InvalidVersion):
        pass
    else:
        if parsed >= _MIN_LITELLM_VERSION:
            return parsed
    _warn_litellm(
        "Unsupported LiteLLM version %r; router decisions disabled (minimum: %s)",
        installed,
        _MIN_LITELLM_VERSION,
    )
    return None


# The config loader resolves a dotted path to an instance (proxy/types_utils/utils.py:8-60).
# Check local package metadata at load; config and HTTP clients remain lazy.
_LITELLM_VERSION = _check_litellm_version()
proxy_handler_instance = RouterAdapter()
