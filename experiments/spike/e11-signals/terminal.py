"""Compare iterator and client SSE events on a synthetic native Messages stream.

Run the E11 command with --terminal-only after the scratch directory argument.
terminal.json records callback order for each request. Callback arrival order
is observational. A successful billing callback alone cannot prove completion.
"""

import asyncio
import json

from probe import FALLBACK, PRIMARY, STAMP, Probe, metadata

PREFIX = ["message_start", "content_block_start", "content_block_delta"]
COMPLETE = [*PREFIX, "content_block_stop", "message_delta", "message_stop"]


def event_types(text: str) -> list[str]:
    """Read the single-data-line SSE frames used by this fixture, not general SSE."""
    types = []
    frame = []
    for line in text.splitlines():
        if line:
            frame.append(line)
        elif frame:
            header, data = frame
            assert header.startswith("event: ") and data.startswith("data: "), frame
            kind = json.loads(data[6:])["type"]
            assert header[7:] == kind, frame
            types.append(kind)
            frame.clear()
    assert not frame, ("incomplete SSE frame", frame)
    return types


class TerminalProbe(Probe):
    # LiteLLM discovers these hook overrides on the concrete callback class.
    async def async_pre_call_hook(self, user_api_key_dict, cache, data, call_type):
        return await super().async_pre_call_hook(
            user_api_key_dict, cache, data, call_type
        )

    async def async_post_call_response_headers_hook(
        self,
        data,
        user_api_key_dict,
        response,
        request_headers=None,
        litellm_call_info=None,
    ):
        return await super().async_post_call_response_headers_hook(
            data, user_api_key_dict, response, request_headers, litellm_call_info
        )

    async def async_post_call_streaming_iterator_hook(
        self, user_api_key_dict, response, request_data
    ):
        stamp = metadata(request_data).get(STAMP)
        assert (
            stamp is not None
            and sum(e["hook"] == "headers" and e["stamp"] == stamp for e in self.events)
            == 1
        ), ("expected one headers hook before body iteration", stamp)
        chunks = []
        async for chunk in response:
            # This probe captures only synthetic responses from the E11 stub.
            chunks.append(chunk)
            yield chunk
        types = event_types(b"".join(chunks).decode("utf-8"))
        self.events.append({"hook": "iterator_end", "stamp": stamp, "types": types})


probe = TerminalProbe()


async def check(client, probe, work, request):
    rows = []
    for plan, expected, group in [
        ("B200", COMPLETE, PRIMARY),
        ("B529-C200", COMPLETE, FALLBACK),
        ("Bmid-C200", [*PREFIX, "error"], PRIMARY),
    ]:
        label = "terminal_" + plan
        response = await client.post("/v1/messages", json=request(label))
        assert response.status_code == 200, (label, response.status_code)
        assert response.headers["content-type"].split(";")[0] == "text/event-stream"
        wire = event_types(response.content.decode("utf-8"))
        async with asyncio.timeout(5):
            while True:
                hooks = [e for e in probe.events if e.get("stamp") == [label, 1]]
                if {"iterator_end", "log_success"} <= {e["hook"] for e in hooks}:
                    break
                await asyncio.sleep(0.01)
        (seen,) = [e["types"] for e in hooks if e["hook"] == "iterator_end"]
        assert seen == wire == expected, (label, seen, wire, expected)
        (success,) = [e for e in hooks if e["hook"] == "log_success"]
        assert success["group"] == group, (label, success)
        rows.append(
            {
                "case": plan,
                "events": wire,
                "served_group": success["group"],
                "hooks": [e["hook"] for e in hooks],
            }
        )
    (work / "terminal.json").write_text(json.dumps(rows, indent=2) + "\n")
