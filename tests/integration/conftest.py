import json

import pytest

from tests.integration.cases import http_client
from tests.integration.cases.http_client import BYPASS_INPUTS, body, send
from tests.integration.drivers.litellm_compose import LiteLLMCompose


def strings(value, *, skip=()):
    if isinstance(value, str):
        if value:
            yield value
    elif isinstance(value, list):
        for item in value:
            yield from strings(item, skip=skip)
    elif isinstance(value, dict):
        for key, item in value.items():
            if key not in skip:
                yield from strings(item, skip=skip)


@pytest.fixture(scope="session")
def client_texts():
    texts = {}
    case = "control"
    original = http_client.urlopen

    def set_case(node_id):
        nonlocal case
        case = node_id

    def remember(value):
        texts.setdefault(value, set()).add(case)

    keywords = {
        "nothink",
        "maxthink",
        "highthink",
        "lowthink",
        "morethink",
        "lessthink",
    }

    def capture(request, **kwargs):
        for name, value in request.header_items():
            if name.lower() == "authorization":
                remember(value.removeprefix("Bearer "))
            elif name.lower() == "x-api-key":
                remember(value)
        payload = json.loads(request.data)
        for field in ("messages", "input", "system", "tools"):
            for text in strings(
                payload.get(field), skip={"role", "type", "name", "id", "tool_use_id"}
            ):
                remember(text)
                word, _, tail = text.partition(" ")
                if word in keywords and tail:
                    remember(tail)
        for text in strings(payload.get("metadata")):
            remember(text)
        return original(request, **kwargs)

    # This boundary also captures requests made by the lost-outcome worker thread.
    with pytest.MonkeyPatch.context() as patch:
        patch.setattr(http_client, "urlopen", capture)
        yield texts, set_case


def check_private_logs(stack, client_texts):
    violation = stack.log_privacy_violation(client_texts[0])
    if violation:
        # Traceback argument reprs can contain the submitted values.
        pytest.fail(violation, pytrace=False)


@pytest.fixture(scope="session")
def stack():
    return LiteLLMCompose()


@pytest.fixture(scope="session")
def controls(stack, client_texts):
    stack.start(control=True)
    result = {}
    for bad_request in (False, True):
        client_texts[1]("control:bad_request" if bad_request else "control:messages")
        stack.script({"A": {"status": 400}} if bad_request else {})
        status, headers, response = send(stack.ingress, body())
        assert status == (400 if bad_request else 200)
        assert "x-router-decision" not in headers
        (call,) = stack.calls()
        result[bad_request] = call, status, response
    for path, payload in BYPASS_INPUTS.items():
        client_texts[1](f"control:{path}")
        stack.script({})
        status, headers, _ = send(stack.ingress, payload, path=path)
        assert status == 200, f"no-adapter control for {path} returned {status}"
        assert "x-router-decision" not in headers
        (result[path],) = stack.calls()
    check_private_logs(stack, client_texts)
    return result


@pytest.fixture(scope="session")
def gateway(stack, controls, client_texts):
    stack.start(control=False)
    yield stack
    check_private_logs(stack, client_texts)


@pytest.fixture(autouse=True)
def reset_provider(gateway, client_texts, request):
    client_texts[1](request.node.nodeid)
    gateway.script({})
    gateway.clear_holds()
    gateway.classifier_script({"route": "A", "activity": "A", "delay_ms": 0})
    yield
    gateway.script({})
    gateway.clear_holds()
