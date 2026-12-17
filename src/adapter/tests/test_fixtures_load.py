"""Load the shared contract, not a running router or adapter."""

import base64
import hashlib
import hmac
import json
import math
import re
import uuid
from pathlib import Path

import pytest
import yaml
from jsonschema import Draft202012Validator, ValidationError
from referencing import Registry, Resource
from referencing.jsonschema import DRAFT202012

CONTRACT = Path(__file__).resolve().parents[3] / "api"
FIXTURES = CONTRACT / "fixtures"
WIRE = "https://fixtures.invalid/openapi.json"
FORMAT = "https://fixtures.invalid/fixture-format.json"
HTTP_COMPONENT = {
    "/v1/route": "RouteRequest",
    "/v1/outcome": "Outcome",
    "/v1/attempt": "Attempt",
}

TOKEN = re.compile(r"<[a-zA-Z0-9_-]+>")
PATTERNS = {
    "<uuid7>": re.compile(
        r"[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}",
        re.I | re.ASCII,
    ),
    "<receipt>": re.compile(r"^[A-Za-z0-9_-]{122,291}$"),
    "<sha256>": re.compile(r"[0-9a-f]{64}"),
}
EXAMPLES = {
    "<uuid7>": "018bcfe5-6800-7000-8000-000000000000",
    "<receipt>": "AQABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4fAYvP5WgAcACAAAAAAAAAAAGLz-VoAHAAgAAAAAAAAAP-3LqYdlQyEAt0ZW5hbnQtdGVzdMrxnmylJrq5RlkAjJsjbEw",
    "<sha256>": "a" * 64,
    "<ts>": 1700000000000,
    "<any>": None,
}


def example(v):
    if isinstance(v, dict):
        return {k: example(item) for k, item in v.items()}
    if isinstance(v, list):
        return [example(item) for item in v]
    if isinstance(v, str) and TOKEN.fullmatch(v):
        if v not in EXAMPLES:
            raise ValueError(f"unknown matcher {v}")
        return EXAMPLES[v]
    return v


def match(expected, actual):
    if isinstance(expected, dict):
        return (
            isinstance(actual, dict)
            and expected.keys() == actual.keys()
            and all(match(v, actual[k]) for k, v in expected.items())
        )
    if isinstance(expected, list):
        return (
            isinstance(actual, list)
            and len(expected) == len(actual)
            and all(match(e, a) for e, a in zip(expected, actual, strict=False))
        )
    if isinstance(expected, str) and TOKEN.fullmatch(expected):
        if expected == "<any>":
            return True
        if expected == "<ts>":
            return (
                type(actual) in (int, float) and 0 <= actual < 2**64 and actual % 1 == 0
            )
        pattern = PATTERNS.get(expected)
        return (
            pattern is not None
            and isinstance(actual, str)
            and pattern.fullmatch(actual) is not None
        )
    if type(expected) in (int, float) and type(actual) in (int, float):
        return expected == actual
    return type(expected) is type(actual) and expected == actual


@pytest.fixture(scope="module")
def registry():
    # No network retrieval: only these two local resources and built-in metaschemas.
    return Registry().with_resources(
        [
            (
                WIRE,
                Resource.from_contents(
                    yaml.safe_load((CONTRACT / "openapi.yaml").read_text()), DRAFT202012
                ),
            ),
            (
                FORMAT,
                Resource.from_contents(
                    json.loads((CONTRACT / "fixture-format.json").read_text())
                ),
            ),
        ]
    )


def validate(registry, location, value):
    Draft202012Validator({"$ref": location}, registry=registry).validate(value)


def wire(registry, component, value):
    validate(registry, f"{WIRE}#/components/schemas/{component}", value)


def response_error(registry, path, status, code):
    if type(status) is not int:
        raise ValueError("HTTP status must be an integer")
    pointer = path.replace("/", "~1")
    validate(
        registry,
        f"{WIRE}#/paths/{pointer}/post/responses/{status}/content/application~1json/schema",
        {"error": code},
    )


def check_invalid_patch(registry, reply):
    with pytest.raises(ValidationError):
        wire(registry, "RouteReply", reply)
    for patch in reply.get("patch", []):
        if patch.get("path") == "/temperature":
            patch["path"] = "/thinking"
            try:
                wire(registry, "RouteReply", reply)
            finally:
                patch["path"] = "/temperature"
            return
    raise ValueError("guard 5 fixture lacks the denied patch path")


def check_catalog(registry, case_path, catalog):
    if isinstance(catalog, str):
        if Path(catalog).is_absolute() or Path(catalog).suffix != ".json":
            raise ValueError("catalog must be a relative JSON path")
        path = (case_path.parent / catalog).resolve()
        if not path.is_relative_to(case_path.parent.parent.resolve()):
            raise ValueError("catalog must be inside fixtures")
        try:
            catalog = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, ValueError) as e:
            raise ValueError(f"catalog: {e}") from e
    try:
        validate(registry, f"{FORMAT}#/$defs/catalog", catalog)
    except ValidationError as e:
        raise ValueError(f"catalog: {e.message}") from e
    check_catalog_policy(catalog)


def normalized_rollout(catalog):
    legacy = catalog.get("routingEngine")
    legacy_engine = "auto" if legacy == "auto" else "table"
    rollout = catalog.get("rollout")
    if rollout is None:
        return {
            "state": "shadow" if legacy == "shadow" else "live",
            "engine": legacy_engine,
        }
    if legacy is not None and rollout["engine"] != legacy_engine:
        raise ValueError("catalog: rollout.engine conflicts with routingEngine")
    return rollout


def check_catalog_policy(catalog):
    normalized_rollout(catalog)
    models = catalog["models"]
    providers = {model["provider"] for model in models.values()}
    if len(providers) > 1 and any(
        model.get("requiresOwnHistory") for model in models.values()
    ):
        raise ValueError("catalog: requiresOwnHistory needs a single provider")
    groups = {model["gateway_model"] for model in models.values()}
    for alias, group in catalog["aliasDefaults"].items():
        if group not in groups:
            raise ValueError(
                f"catalog: aliasDefaults.{alias} refers to an unknown gateway group"
            )
    if set(catalog["candidateOrder"]) != models.keys():
        raise ValueError(
            "catalog: candidateOrder must list every model alias exactly once"
        )

    def check_routes(prefix, routes):
        for tier, cell in routes.items():
            model = models.get(cell["model"])
            if model is None:
                raise ValueError(
                    f"catalog: {prefix}.{tier}.model refers to an unknown model"
                )
            if cell["effort"] not in model["efforts"]:
                raise ValueError(
                    f"catalog: {prefix}.{tier}.effort is unsupported by its model"
                )

    check_routes("routes", catalog["routes"])
    for activity, routes in catalog.get("activities", {}).items():
        check_routes(
            f"activities.{activity}",
            {
                tier: {**catalog["routes"][tier], **cell}
                for tier, cell in routes.items()
            },
        )


def routed_alias(model, given):
    adapter = given.get("adapter", {})
    if "routed_aliases" in adapter:
        return model in adapter["routed_aliases"]
    return model.startswith("router/")


def valid_group(identity, given):
    group = identity.get("group")
    if group is None:
        group = given.get("adapter", {}).get("default_group")
        if group is None:
            return True
    return (
        isinstance(group, str)
        and 1 <= len(group.encode()) <= 256
        and "\x1f" not in group
    )


def check_route_input(registry, original, given, raw, want):
    body = original["body"]
    model = body.get("model")
    if model != original["requested_model"]:
        raise ValueError("input.requested_model does not match input.body.model")
    headers, identity = original["headers"], original["identity"]
    if identity.get("session") != headers.get(
        "X-Claude-Code-Session-Id"
    ) or identity.get("child") != headers.get("X-Claude-Code-Agent-Id", "main"):
        raise ValueError("input.identity session or child does not match input.headers")
    routed = (
        original.get("call_type", "anthropic_messages") == "anthropic_messages"
        and routed_alias(model, given)
        and valid_group(identity, given)
    )
    projected = raw["projection"]
    if routed != (projected is not None):
        raise ValueError("expect.projection does not match input routing eligibility")
    if not routed:
        if raw["reply"] is not None or raw["applied"] != "unchanged":
            raise ValueError(
                "null projection requires a null reply and unchanged apply"
            )
        return
    wire(registry, "RouteRequest", want["projection"])
    for field in ("requested_model", "allowed_models"):
        if not match(projected[field], original[field]):
            raise ValueError(f"projection.{field} does not match input")
    adapter = given.get("adapter", {})
    resolved = dict(identity)
    if identity.get("group") is None:
        resolved["group"] = adapter.get("default_group", "")
    if not match(projected["identity"], resolved):
        raise ValueError("projection.identity does not match input")
    if not match(without_tool_act(projected["request"]), projection(body)):
        raise ValueError("projection.request does not match input.body")


def has_state_matcher(value):
    if isinstance(value, str):
        return TOKEN.fullmatch(value) is not None
    if isinstance(value, dict):
        return any(
            TOKEN.fullmatch(key) or has_state_matcher(item)
            for key, item in value.items()
        )
    if isinstance(value, list):
        return any(has_state_matcher(item) for item in value)
    return False


def check_rating(rating):
    if not math.isclose(math.fsum(rating["p"].values()), 1, abs_tol=1e-12, rel_tol=0):
        raise ValueError("tier probabilities must sum to one")


def check_state_snapshots(*snapshots):
    for snapshot in snapshots:
        if snapshot is None:
            continue
        if has_state_matcher(snapshot):
            raise ValueError("state snapshots must not contain matcher tokens")
        if "rate" in snapshot:
            check_rating(snapshot["rate"])
        for entry in snapshot.get("pend", {}).values():
            if "r" in entry:
                rate = entry["r"]
                check_rating(rate)
                if "v" in entry and any(
                    entry["v"][field] != rate[field] for field in ("n", "k")
                ):
                    raise ValueError("pending vote n and k must match its rating")
        if "vote" in snapshot:
            vote = snapshot["vote"]
            previous = vote["reset_n"]
            for length, (_, sequence, cap) in enumerate(vote["l"], start=1):
                if sequence <= previous or length > cap:
                    raise ValueError(
                        "vote list must be ordered after reset and already folded to its caps"
                    )
                previous = sequence


def reply_vectors(data):
    base = example(data["base"])
    for row in data["cases"]:
        yield row["name"], base | example(row["changes"]), row["reject_check"]


def check_case(registry, kind, path, data):
    try:
        validate(registry, f"{FORMAT}#/$defs/{kind}", data)
    except ValidationError as e:
        raise ValueError(f"fixture envelope: {e.message}") from e
    if kind == "route-reply":
        wire(registry, "RouteReply", example(data["base"]))
        for _, reply, _ in reply_vectors(data):
            with pytest.raises(ValidationError):
                wire(registry, "RouteReply", reply)
    elif kind == "catalog":
        check_catalog_policy(data)
    elif kind == "auto-snapshot":
        check_state_snapshots(data)
    elif kind == "route":
        given = data["given"]
        check_catalog(registry, path, given["catalog"])
        raw = data["expect"]
        if isinstance(given["classifier"], dict):
            check_rating(given["classifier"]["rating"])
        check_state_snapshots(
            given["state"], given.get("commit_conflict"), raw["state_after"]
        )
        want = example(raw)
        check_route_input(registry, data["input"], given, raw, want)
        if want["reject_check"] == 5 and given.get("reply_stub") is not True:
            raise ValueError("guard 5 requires reply_stub: true")
        reply = want["reply"]
        if reply is not None:
            if "status" in reply:
                if given.get("reply_stub") is not True:
                    raise ValueError("route error requires reply_stub: true")
                if reply.keys() != {"status", "error"}:
                    raise ValueError("route error requires only status and error")
                response_error(registry, "/v1/route", reply["status"], reply["error"])
            elif want["reject_check"] == 5:
                check_invalid_patch(registry, reply)
            else:
                wire(registry, "RouteReply", reply)
        if "outcome" in want:
            wire(registry, "Outcome", want["outcome"])
    elif kind == "http":
        want, request = data["expect"], data["request"]
        path = request["path"]
        if "body_size" in request and request["body_size"] <= http_body_limit(path):
            raise ValueError("body_size must exceed the endpoint limit")
        if want["error"] is not None:
            response_error(registry, path, want["status"], want["error"])
        elif want["status"] != (200 if path == "/v1/route" else 204):
            raise ValueError("unexpected HTTP success status")
        if data.get("status") == "draft":
            if "body" in request:
                wire(registry, HTTP_COMPONENT[path], json.loads(request["body"]))
        elif http_result(registry, data) != want:
            raise ValueError("HTTP reference result does not match expect")
    elif kind == "patch":
        for entry in data:
            if patch(registry, entry["input"]) is not entry["expect"]:
                raise ValueError("patch reference result does not match expect")
    elif kind in REFERENCES:
        for entry in data:
            want = example(entry["expect"])
            if kind == "projection" and entry["expect"] is not None:
                if not isinstance(entry["expect"], dict):
                    raise ValueError(
                        "projection expectation must be an object or literal null"
                    )
                wire(registry, "Projection", want)


def digest(text):
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


def fingerprint(blocks):
    ids = [b["id"] for b in blocks if b["type"] == "tool_use"]
    if ids:
        return digest(json.dumps(ids, ensure_ascii=False, separators=(",", ":")))
    return digest("".join(b["text"] for b in blocks if b["type"] == "text")[:512])


def scope(identity):
    if identity["session"] is None:
        return None
    parts = [identity[k] for k in ("tenant", "group", "principal", "session")]
    return digest("\x1f".join([*parts, identity.get("child", "main")]))


def clip(text, limit):
    return text if len(text) <= limit else text[: limit // 2] + text[-(limit // 2) :]


def without_tool_act(value):
    # The wire schema checks act; classification itself stays fixture data.
    if not isinstance(value, dict):
        return value
    return value | {
        "messages": [
            message
            | {
                "content": [
                    {k: v for k, v in block.items() if k != "act"}
                    if block["type"] == "tool_use"
                    else block
                    for block in message["content"]
                ]
            }
            for message in value["messages"]
        ]
    }


def test_without_tool_act_preserves_opaque_config():
    block = {"type": "tool_use", "act": "read", "id": "toolu_test", "name": "Check"}
    messages = [{"role": "assistant", "content": [block]}]
    original = {
        "messages": messages,
        "thinking": {"type": "tool_use", "act": "original"},
        "output_config": {"nested": {"type": "tool_use", "act": "original"}},
    }
    actual = without_tool_act(original)
    assert actual["messages"][0]["content"] == [
        {"type": "tool_use", "id": "toolu_test", "name": "Check"}
    ]
    assert actual["thinking"] == {"type": "tool_use", "act": "original"}
    assert actual["output_config"] == {
        "nested": {"type": "tool_use", "act": "original"}
    }
    assert block["act"] == "read"


def projection(body):
    """Only project forms covered by the vectors; no gateway parsing or policy here."""
    sizes = {}

    def add_size(key, size):
        sizes[key] = sizes.get(key, 0) + size

    def block(b, role):
        match b["type"]:
            case "text":
                return {"type": "text", "text": b["text"]}
            case "image":
                return {"type": "image"}
            case "tool_use":
                if role == "assistant" and isinstance(b.get("input"), dict):
                    args = json.dumps(
                        b["input"], ensure_ascii=False, separators=(",", ":")
                    )
                    add_size("tool_use_chars", len(args))
                return {k: b[k] for k in ("type", "id", "name")}
            case "tool_result":
                content = b["content"]
                if isinstance(content, list):
                    content = "\n".join(
                        part["text"] for part in content if part["type"] == "text"
                    )
                if not isinstance(content, str):
                    raise ValueError("invalid content")
                add_size("tool_result_chars", len(content))
                return {
                    "type": "tool_result",
                    "tool_use_id": b["tool_use_id"],
                    "is_error": b.get("is_error", False),
                    "text": clip(content, 8000),
                }
            case "thinking" | "redacted_thinking":
                if (
                    role == "assistant"
                    and b["type"] == "thinking"
                    and isinstance(b.get("thinking"), str)
                ):
                    add_size("thinking_chars", len(b["thinking"]))
                value = b["signature"] if "signature" in b else b["data"]
                return {"type": b["type"], "signature_sha256": digest(value)}

    out = {k: body[k] for k in ("max_tokens", "thinking", "output_config") if k in body}
    if "tools" in body:
        out["tools"] = [{"name": t["name"]} for t in body["tools"]]
        out["tools_chars"] = len(
            json.dumps(body["tools"], ensure_ascii=False, separators=(",", ":"))
        )
    if "system" in body:
        out["system_chars"] = sum(
            len(b["text"]) for b in body["system"] if b["type"] == "text"
        )
        out["system"] = [
            {"type": "text", "text": clip(b["text"], 4000)}
            for b in body["system"]
            if b["type"] == "text"
        ]

    def message(m):
        content = m["content"]
        if isinstance(content, str):
            content = [{"type": "text", "text": content}]
        if not isinstance(content, list):
            raise ValueError("invalid content")
        return {
            "role": m["role"],
            "content": [p for b in content if (p := block(b, m["role"])) is not None],
        }

    try:
        out["messages"] = [message(m) for m in body["messages"]]
    except (KeyError, TypeError, ValueError):
        return None
    out.update(sizes)
    return out


def receipt(value):
    token = value["receipt"]
    if not isinstance(token, str) or not re.fullmatch(r"[A-Za-z0-9_-]+", token):
        return None
    try:
        raw = base64.b64decode(
            token + "=" * (-len(token) % 4), altchars=b"-_", validate=True
        )
    except ValueError:
        return None
    if (
        len(raw) < 91
        or raw[0] != 1
        or not 1 <= raw[73] <= 128
        or len(raw) != 90 + raw[73]
        or base64.urlsafe_b64encode(raw).decode().rstrip("=") != token
    ):
        return None
    if not raw[74:-16].isascii():
        return None
    keys = [value["current_key"], value.get("previous_key")]
    if not any(
        hmac.compare_digest(
            hmac.digest(key.encode(), raw[:-16], "sha256")[:16], raw[-16:]
        )
        for key in keys
        if key is not None
    ):
        return None
    return {
        "scope_hash": raw[1:33].hex(),
        "attempt_id": str(uuid.UUID(bytes=raw[33:49])),
        "decision_id": str(uuid.UUID(bytes=raw[49:65])),
        "tenant": raw[74:-16].decode("ascii"),
        "seq": str(int.from_bytes(raw[65:73], "big")),
    }


def http_body_limit(path):
    return 8 << 20 if path == "/v1/route" else 64 << 10


def http_result(registry, data):
    request = data["request"]
    path, headers = request["path"], request["headers"]
    body = request.get("body", "")
    size = request.get("body_size", len(body.encode()))
    if size > http_body_limit(path):
        return {"status": 413, "error": "too_large"}
    if headers.get("x-router-contract") != "2":
        return {"status": 409, "error": "contract_version"}
    ts, sig = headers["x-router-ts"], headers["x-router-sig"]
    signed = f"{ts}\n{request['method']}\n{path}\n{body}".encode()
    keys = (data["key"], data.get("previous_key"))
    valid = any(
        hmac.compare_digest(
            hmac.new(k.encode(), signed, hashlib.sha256).hexdigest(), sig
        )
        for k in keys
        if k is not None
    )
    if abs(int(ts) - data["now_ms"]) > 30000 or not valid or data.get("replay", False):
        return {"status": 401, "error": "bad_signature"}
    try:
        parsed = json.loads(body)
        wire(registry, HTTP_COMPONENT[path], parsed)
    except (ValueError, ValidationError):
        return {"status": 400, "error": "invalid_request"}
    if path == "/v1/route":
        # JSON Schema accepts integral floats and does not check the int64 range.
        max_tokens = parsed["request"]["max_tokens"]
        if type(max_tokens) is not int or not -(1 << 63) <= max_tokens < (1 << 63):
            return {"status": 400, "error": "invalid_request"}
        for key in ("tool_use_chars", "thinking_chars"):
            if key in parsed["request"] and type(parsed["request"][key]) is not int:
                return {"status": 400, "error": "invalid_request"}
        stateless = parsed["identity"]["session"] is None
    else:
        decoded = receipt(
            {
                "receipt": parsed["receipt"],
                "current_key": data["key"],
                "previous_key": data.get("previous_key"),
            }
        )
        if decoded is None:
            return {"status": 401, "error": "bad_signature"}
        stateless = decoded["scope_hash"] == "0" * 64 and decoded["seq"] == "0"
    if data.get("redis") == "down" and not stateless:
        return {"status": 503, "error": "unavailable"}
    return {"status": 200 if path == "/v1/route" else 204, "error": None}


def patch(registry, value):
    try:
        wire(registry, "Patch", value)
    except ValidationError:
        return False
    return True


REFERENCES = {
    "fingerprint": fingerprint,
    "scope": scope,
    "projection": projection,
    "receipt": receipt,
}


def fixture_kind(path):
    return (
        path.stem if path.parent.name in ("fixtures", "vectors") else path.parent.name
    )


FILES = sorted(
    path
    for path in FIXTURES.rglob("*.json")
    if not path.is_symlink() and path.is_file()
)


@pytest.mark.parametrize(
    "path", FILES, ids=lambda path: str(path.relative_to(FIXTURES))
)
def test_load_fixture(registry, path):
    kind = fixture_kind(path)
    data = json.loads(path.read_text(encoding="utf-8"))
    check_case(registry, kind, path, data)
    if kind in REFERENCES:
        for row in data:
            want = (
                without_tool_act(row["expect"])
                if kind == "projection"
                else row["expect"]
            )
            assert match(want, REFERENCES[kind](row["input"])), row["name"]


def test_fixture_inventory(registry):
    for path in FIXTURES.rglob("*"):
        if path == FIXTURES / "README.md":
            continue
        assert not path.is_symlink(), f"unexpected fixture link {path}"
        assert path.is_dir() or (path.is_file() and path.suffix == ".json"), (
            f"unexpected fixture file {path}"
        )
    spec = registry.contents(WIRE)
    codes = spec["components"]["schemas"]["Error"]["properties"]["error"]["enum"]
    required = set(registry.contents(FORMAT)["x-required-fixtures"])
    required.update(f"route/route-{code}.json" for code in codes)
    assert not (
        missing := required - {path.relative_to(FIXTURES).as_posix() for path in FILES}
    ), sorted(missing)


_DELETE = object()


def changed_fixture(path, fields, value):
    data = json.loads(path.read_text(encoding="utf-8"))
    target = data
    *parents, key = fields
    for parent in parents:
        target = target[parent]
    if value is _DELETE:
        del target[key]
    else:
        target[key] = value
    return data


_TOOL_USE = ("expect", "projection", "request", "messages", 1, "content", 0)


@pytest.mark.parametrize(
    "fixture, field, value, error, message",
    [
        (
            "route/new-ask.json",
            ("expect", "reply", "receipt"),
            "a_b-c",
            ValidationError,
            "does not match",
        ),
        (
            "http/missing-version.json",
            ("expect",),
            {"status": 200, "error": None},
            ValueError,
            "HTTP reference",
        ),
        (
            "http/redis-down-no-session.json",
            ("expect",),
            {"status": 503, "error": "unavailable"},
            ValueError,
            "HTTP reference",
        ),
        (
            "http/stateless-attempt-redis-down.json",
            ("expect",),
            {"status": 503, "error": "unavailable"},
            ValueError,
            "HTTP reference",
        ),
        (
            "route/new-ask.json",
            ("expect", "reply", "reason"),
            "not_routed_protocol",
            ValidationError,
            "not_routed_protocol",
        ),
        (
            "route/new-ask.json",
            ("expect", "reply", "patch"),
            [{"op": "set", "path": "/thinking"}],
            ValidationError,
            "value",
        ),
        (
            "route/new-ask.json",
            ("expect", "reply", "patch"),
            [{"op": "remove", "path": "/thinking", "value": None}],
            ValidationError,
            "valid under any",
        ),
        (
            "route/new-ask.json",
            ("expect", "projection", "protocol"),
            "other",
            ValidationError,
            "protocol",
        ),
        ("route/new-ask.json", ("given",), _DELETE, ValueError, "fixture envelope"),
        (
            "route/new-ask.json",
            ("expect", "projection", "attempt_id"),
            "<uuid8>",
            ValueError,
            "unknown matcher",
        ),
        (
            "route/new-ask.json",
            ("expect", "reply"),
            {"status": 503, "error": "unavailable"},
            ValueError,
            "reply_stub",
        ),
        (
            "route/new-ask.json",
            ("input", "body", "max_tokens"),
            15,
            ValueError,
            "projection.request",
        ),
        (
            "route/new-ask.json",
            ("expect", "projection", "identity", "session"),
            "other",
            ValueError,
            "projection.identity",
        ),
        (
            "route/new-ask.json",
            ("given", "catalog"),
            "../absent.json",
            ValueError,
            "catalog:",
        ),
        ("route/new-ask.json", ("given", "catalog"), {}, ValueError, "catalog:"),
        (
            "route/new-ask.json",
            ("expect", "projection"),
            None,
            ValueError,
            "routing eligibility",
        ),
        (
            "route/new-ask.json",
            ("input", "call_type"),
            "completion",
            ValueError,
            "routing eligibility",
        ),
        ("route/non-messages.json", ("expect", "reply"), {}, ValueError, "null reply"),
        (
            "route/non-router-model.json",
            ("expect", "applied"),
            {},
            ValueError,
            "unchanged apply",
        ),
        (
            "route/guard-5.json",
            ("given", "reply_stub"),
            False,
            ValueError,
            "guard 5 requires reply_stub",
        ),
        (
            "route/unknown-provenance.json",
            (
                "expect",
                "projection",
                "request",
                "messages",
                1,
                "content",
                0,
                "signature_sha256",
            ),
            "<sha256>",
            None,
            "",
        ),
        (
            "route/new-ask.json",
            ("input", "body", "model"),
            "router/other",
            ValueError,
            "input.body.model",
        ),
        (
            "route/new-ask.json",
            ("input", "headers", "X-Claude-Code-Session-Id"),
            "other",
            ValueError,
            "input.headers",
        ),
        (
            "route/new-ask.json",
            ("input", "headers", "X-Claude-Code-Agent-Id"),
            "other",
            ValueError,
            "input.headers",
        ),
        (
            "http/route-too-large.json",
            ("request", "body_size"),
            8 << 20,
            ValueError,
            "body_size",
        ),
        (
            "http/outcome-too-large.json",
            ("request", "body_size"),
            64 << 10,
            ValueError,
            "body_size",
        ),
        (
            "http/route-too-large.json",
            ("expect",),
            {"status": 200, "error": None},
            ValueError,
            "HTTP reference",
        ),
        (
            "route/continuation.json",
            (*_TOOL_USE, "act"),
            _DELETE,
            ValidationError,
            "not valid under any",
        ),
        (
            "route/continuation.json",
            (*_TOOL_USE, "act"),
            "write",
            ValidationError,
            "not valid under any",
        ),
        (
            "route/continuation.json",
            (*_TOOL_USE, "input"),
            {"file_path": "docs/guide.md"},
            ValidationError,
            "not valid under any",
        ),
        (
            "route/new-ask.json",
            ("expect", "reply", "reason"),
            "unknown_reason",
            ValidationError,
            "unknown_reason",
        ),
        ("route/new-ask.json", ("expect", "reply", "reason"), "tmp_refit", None, ""),
        ("vectors/route-reply.json", ("cases",), [], ValueError, "fixture envelope"),
    ],
)
def test_invalid_fixture(registry, fixture, field, value, error, message):
    path = FIXTURES / fixture
    data = changed_fixture(path, field, value)
    if error is None:
        check_case(registry, fixture_kind(path), path, data)
    else:
        with pytest.raises(error, match=re.escape(message)):
            check_case(registry, fixture_kind(path), path, data)


_STATE_ENVELOPE = "fixture envelope"
_VOTE_ORDER = "vote list must be ordered after reset"
_PENDING = "given.commit_conflict.pend.018bcfe5-6800-7000-8000-000000000001"


@pytest.mark.parametrize(
    "fixture, field, value, message",
    [
        ("late-rating", "expect.state_after.rd", 2, _STATE_ENVELOPE),
        ("late-rating", "given.state.rate.due", False, _STATE_ENVELOPE),
        ("late-rating", "expect.state_after.rate.due", False, _STATE_ENVELOPE),
        ("late-rating", "expect.state_after.rate.due", None, _STATE_ENVELOPE),
        ("late-rating", "given.state.rate.t", "1", _STATE_ENVELOPE),
        ("late-rating", "given.state.rate.k", 0, _STATE_ENVELOPE),
        ("late-rating", "given.state.rate.p.low", 0.5, "sum to one"),
        ("conflict", "given.classifier.rating.p.high", 0.5, "sum to one"),
        ("conflict", f"{_PENDING}.r.p.high", 0.5, "sum to one"),
        ("late-rating", "given.state.vote.t", "1", _STATE_ENVELOPE),
        ("late-rating", "given.state.vote.m", True, _STATE_ENVELOPE),
        ("late-rating", "given.state.vote.l", [["low", 1]], _STATE_ENVELOPE),
        ("late-rating", "given.state.vote.reset_n", 1, _VOTE_ORDER),
        (
            "late-rating",
            "given.state.vote.l",
            [["low", 2, 2], ["low", 1, 2]],
            _VOTE_ORDER,
        ),
        (
            "late-rating",
            "given.state.vote.l",
            [["low", 1, 2], ["low", 2, 1]],
            _VOTE_ORDER,
        ),
        ("lineage-reset", "given.state.fail.idx", "4", _STATE_ENVELOPE),
        ("lineage-reset", "given.state.fail.seen", ["b2"], _STATE_ENVELOPE),
        ("conflict", f"{_PENDING}.fb.tier", "uncertain", _STATE_ENVELOPE),
        (
            "conflict",
            f"{_PENDING}.fb",
            {"m": "route-peak", "e": "high"},
            _STATE_ENVELOPE,
        ),
        (
            "cross-provider-new-ask",
            "given.state.cache.mock-a/route-small/mock-a-deployment/low.out",
            -1,
            _STATE_ENVELOPE,
        ),
        ("late-rating", "given.state.pin.tier", "uncertain", _STATE_ENVELOPE),
        ("conflict", f"{_PENDING}.tier", "uncertain", _STATE_ENVELOPE),
        ("conflict", f"{_PENDING}.c", None, _STATE_ENVELOPE),
        ("conflict", f"{_PENDING}.v", {"n": 3, "add": "high"}, _STATE_ENVELOPE),
        ("late-rating", "given.state.pin.m", "<any>", "must not contain matcher"),
        ("conflict", f"{_PENDING}.e", "<unknown>", "must not contain matcher"),
        (
            "late-rating",
            "expect.state_after.vote.route",
            ["route-small", "<any>"],
            "must not contain matcher",
        ),
        (
            "late-rating",
            "given.state.cache",
            {"<any>": {"at": 0, "reads": 0, "in": 0, "out": 0}},
            "must not contain matcher",
        ),
        ("conflict", f"{_PENDING}.v.n", 2, "pending vote n and k"),
        ("conflict", f"{_PENDING}.v.k", 1, "pending vote n and k"),
        (
            "late-rating",
            "expect.state_after.pend",
            {
                "018bcfe5-6800-4000-8000-000000000002": {
                    "m": "route-small",
                    "e": "low",
                    "d": "mock-a",
                    "seq": 4,
                    "exp": 1700000600000,
                    "c": 3,
                    "tier": "low",
                }
            },
            _STATE_ENVELOPE,
        ),
        (
            "lease-busy",
            "given.state.lease.a",
            "018bcfe5-6800-4000-8000-000000000001",
            _STATE_ENVELOPE,
        ),
        ("auto-snapshot", "rate.obs", "5", _STATE_ENVELOPE),
        ("auto-snapshot", "rate.phase.choice", "other", _STATE_ENVELOPE),
        ("auto-snapshot", "auto.demand", 1.5, _STATE_ENVELOPE),
        ("auto-snapshot", "auto.routedDemand", 1.25, _STATE_ENVELOPE),
        ("auto-snapshot", "auto.mode", "unknown", _STATE_ENVELOPE),
        ("auto-snapshot", "auto", {"act": "code"}, None),
        (
            "auto-snapshot",
            "pend.018bcfe5-6800-7000-8000-000000000001.a",
            {"tmp": 8},
            None,
        ),
        (
            "auto-snapshot",
            "pend.018bcfe5-6800-7000-8000-000000000001.a",
            {"tmp": 8, "accept": 1.5},
            _STATE_ENVELOPE,
        ),
        (
            "auto-snapshot",
            "pend.018bcfe5-6800-7000-8000-000000000001.a",
            {"demand": 2},
            _STATE_ENVELOPE,
        ),
        ("auto-snapshot", "rate.obs", None, _STATE_ENVELOPE),
        ("auto-snapshot", "rate.t", 2, _STATE_ENVELOPE),
        (
            "auto-snapshot",
            "pend.018bcfe5-6800-7000-8000-000000000001.a.demandCause",
            "escalation",
            _STATE_ENVELOPE,
        ),
        (
            "auto-snapshot",
            "pend.018bcfe5-6800-7000-8000-000000000001.a.headroom",
            True,
            _STATE_ENVELOPE,
        ),
    ],
)
def test_invalid_state_snapshot(registry, fixture, field, value, message):
    path = (
        FIXTURES / ("" if fixture == "auto-snapshot" else "route") / f"{fixture}.json"
    )
    data = changed_fixture(path, field.split("."), value)
    if message is None:
        check_case(registry, fixture_kind(path), path, data)
    else:
        with pytest.raises(ValueError, match=message):
            check_case(registry, fixture_kind(path), path, data)


@pytest.mark.parametrize(
    "expected, actual, ok",
    [
        ("<uuid7>", EXAMPLES["<uuid7>"], True),
        ("<uuid7>", "018bcfe5-6800-4000-8000-000000000000", False),
        ("<receipt>", EXAMPLES["<receipt>"], True),
        ("<receipt>", "a_b-c", False),
        ("<receipt>", EXAMPLES["<receipt>"] + "=", False),
        ("<receipt>", "a+b/c", False),
        ("<sha256>", "f" * 64, True),
        ("<sha256>", "F" * 64, False),
        ("<ts>", 1700000000000, True),
        ("<ts>", 1.5, False),
        ([[{"a": "<any>"}]], [[{"a": None}]], True),
        ({"a": "<any>"}, {"a": None, "b": None}, False),
        ({"a": "<any>"}, {"b": None}, False),
        ("<nope>", "<nope>", False),
        (True, 1, False),
    ],
)
def test_match(expected, actual, ok):
    assert match(expected, actual) is ok


def test_receipt_reference():
    attempt_id = "018bcfe5-6800-7000-8000-000000000001"
    decision_id = "018bcfe5-6800-7000-8000-000000000002"
    payload = (
        b"\x01"
        + bytes(range(32))
        + uuid.UUID(attempt_id).bytes
        + uuid.UUID(decision_id).bytes
        + (2**64 - 1).to_bytes(8, "big")
        + b"\x01t"
    )
    raw = payload + hmac.digest(b"old", payload, "sha256")[:16]
    token = base64.urlsafe_b64encode(raw).decode().rstrip("=")
    value = {"receipt": token, "current_key": "new", "previous_key": "old"}
    assert receipt(value) == {
        "scope_hash": bytes(range(32)).hex(),
        "attempt_id": attempt_id,
        "decision_id": decision_id,
        "tenant": "t",
        "seq": str(2**64 - 1),
    }
    for invalid in (
        token + "=",
        token[:-1],
        token + "!",
        token[:-1] + ("A" if token[-1] != "A" else "B"),
    ):
        assert receipt(value | {"receipt": invalid}) is None
    assert receipt(value | {"previous_key": "wrong"}) is None
    assert receipt(value | {"current_key": "old", "previous_key": None}) is not None


def test_projection_content_reference():
    body = {"messages": [{"role": "user", "content": "hello"}]}
    assert projection(body)["messages"][0]["content"] == [
        {"type": "text", "text": "hello"}
    ]
    body["messages"][0]["content"] = [
        {
            "type": "tool_result",
            "tool_use_id": "x",
            "content": [
                {"type": "text", "text": "a"},
                {"type": "image"},
                {"type": "text", "text": "b"},
            ],
        }
    ]
    assert projection(body)["messages"][0]["content"] == [
        {"type": "tool_result", "tool_use_id": "x", "is_error": False, "text": "a\nb"}
    ]
    body["messages"][0]["content"] = 1
    assert projection(body) is None


def test_http_precedence_reference(registry):
    path = FIXTURES / "http/valid-signature.json"
    data = json.loads(path.read_text())
    request = data["request"]
    request["headers"]["x-router-contract"] = "1"
    request["headers"]["x-router-sig"] = "0" * 64
    request["body"] = "{"
    data["redis"] = "down"
    assert http_result(registry, data) == {"status": 409, "error": "contract_version"}
    request.pop("body")
    request["body_size"] = (8 << 20) + 1
    assert http_result(registry, data) == {"status": 413, "error": "too_large"}
    request.pop("body_size")
    request["body"] = "{"
    request["headers"]["x-router-contract"] = "2"
    assert http_result(registry, data) == {"status": 401, "error": "bad_signature"}
    signed = f"{request['headers']['x-router-ts']}\nPOST\n/v1/route\n{{".encode()
    request["headers"]["x-router-sig"] = hmac.new(
        data["key"].encode(), signed, hashlib.sha256
    ).hexdigest()
    assert http_result(registry, data) == {"status": 400, "error": "invalid_request"}


def test_draft_http_still_validates_shape(registry):
    path = FIXTURES / "http/attempt.json"
    data = json.loads(path.read_text())
    data.update(status="draft", blocked_by="test unresolved outcome")
    data["request"]["body"] = "{}"
    with pytest.raises(ValidationError, match="required property"):
        check_case(registry, "http", path, data)


def test_projection_expectation_requires_object_or_literal_null(registry):
    path = FIXTURES / "vectors/projection.json"
    row = json.loads(path.read_text())[0]
    row["expect"] = "<any>"
    with pytest.raises(ValueError, match="projection expectation must be an object"):
        check_case(registry, "projection", path, [row])


@pytest.mark.parametrize("field", ["tool_use_chars", "thinking_chars"])
@pytest.mark.parametrize("value", [-1, 2147483648, None, False, 1.5, "3"])
def test_invalid_assistant_counts(registry, field, value):
    with pytest.raises(ValidationError):
        wire(registry, "Projection", {"messages": [], "max_tokens": 32, field: value})
