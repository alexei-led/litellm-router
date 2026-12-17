import json

from adapter_test_support import modules as modules


def test_projection_counts_large_tool_definitions(modules):
    adapter, _ = modules
    tools = [{"name": "search", "description": "x" * 40000}]
    projection = adapter.project_request(
        {
            "messages": [{"role": "user", "content": "hi"}],
            "system": "hello",
            "tools": tools,
            "max_tokens": 100,
        }
    )
    assert projection["tools_chars"] == len(
        json.dumps(tools, ensure_ascii=False, separators=(",", ":"))
    )
    assert projection["system_chars"] == 5


def test_full_system_size_and_absent_fields(modules):
    adapter, _ = modules
    body = {"messages": [{"role": "user", "content": "hi"}], "max_tokens": 100}
    assert "tools_chars" not in adapter.project_request(body)
    assert "system_chars" not in adapter.project_request(body)
    assert "tool_result_chars" not in adapter.project_request(body)
    body["system"] = "é" * 5000
    projection = adapter.project_request(body)
    assert projection["system_chars"] == 5000
    assert len(projection["system"][0]["text"]) == 4000


def test_full_normalized_tool_result_size(modules):
    adapter, _ = modules
    blocks = [
        {"type": "tool_result", "tool_use_id": "a", "content": "é" * 9000},
        {
            "type": "tool_result",
            "tool_use_id": "b",
            "is_error": True,
            "content": [{"type": "text", "text": "一"}, {"type": "text", "text": "二"}],
        },
    ]
    result = adapter.project_request(
        {"messages": [{"role": "user", "content": blocks}], "max_tokens": 100}
    )
    assert result["tool_result_chars"] == 9003
    assert len(result["messages"][0]["content"][0]["text"]) == 8000
    assert result["messages"][0]["content"][1]["text"] == "一\n二"


def test_empty_assistant_values_and_untrusted_counts(modules):
    adapter, _ = modules
    blocks = [
        {"type": "tool_use", "id": "a", "name": "Edit", "input": {}},
        {"type": "thinking", "signature": "sig", "thinking": ""},
        {"type": "thinking", "signature": "sig", "thinking": None},
    ]
    body = {
        "messages": [{"role": "assistant", "content": blocks}],
        "max_tokens": 32,
        "tool_use_chars": 100,
        "thinking_chars": 200,
    }
    result = adapter.project_request(body)
    assert result["tool_use_chars"] == 2
    assert result["thinking_chars"] == 0
    blocks[0]["input"] = None
    del blocks[1]["thinking"]
    result = adapter.project_request(body)
    assert "tool_use_chars" not in result
    assert "thinking_chars" not in result
