import asyncio
from types import SimpleNamespace

import pytest
import tail_probe
from tail_probe import TailProbe, active_trace


@pytest.mark.parametrize("cancel", [False, True])
def test_tail_cpu_excludes_work_while_request_is_suspended(monkeypatch, cancel):
    clock = [0]
    monkeypatch.setattr(tail_probe.time, "thread_time_ns", lambda: clock[0])

    async def scenario():
        started, ready = asyncio.Event(), asyncio.Event()

        async def pre_call_hook():
            clock[0] += 11
            started.set()
            await ready.wait()
            clock[0] += 7

        async def success():
            pass

        async def response_headers():
            pass

        async def app(scope, receive, send):
            assert scope["headers"] == [(b"content-type", b"application/json")]
            await pre_call_hook()
            return 23

        probe = TailProbe(
            app,
            SimpleNamespace(
                pre_call_hook=pre_call_hook,
                post_call_success_hook=success,
                post_call_response_headers_hook=response_headers,
            ),
        )
        scope = {
            "type": "http",
            "path": "/v1/messages",
            "headers": [(b"x-r1-slot", b"37"), (b"content-type", b"application/json")],
        }
        with probe.active():
            async with asyncio.timeout(5), asyncio.TaskGroup() as tasks:
                task = tasks.create_task(probe(scope, None, None))
                await started.wait()
                clock[0] += 1000
                if cancel:
                    task.cancel()
                    with pytest.raises(asyncio.CancelledError):
                        await task
                else:
                    ready.set()
                    await task
        (row,) = probe.snapshot()["requests"]
        assert row["slot"] == 37
        assert row["unfinished"] == 0
        assert {label: cpu for label, _, _, cpu in row["spans"]} == {
            "pre_call_hook": 11 if cancel else 18,
            "proxy": 11 if cancel else 18,
        }

    asyncio.run(scenario())


def test_provider_preparation_tracks_child_not_inherited_background_tasks(monkeypatch):
    cpu, mono = [0], [0]
    monkeypatch.setattr(tail_probe.time, "thread_time_ns", lambda: cpu[0])
    monkeypatch.setattr(tail_probe.time, "monotonic_ns", lambda: mono[0])

    async def scenario():
        yielding, ready = asyncio.Event(), asyncio.Event()

        def transform():
            cpu[0] += 7

        async def provider():
            transform()
            yielding.set()
            await ready.wait()
            trace = active_trace(provider=True)
            assert trace is not None and trace.provider_suspended_ns == 20
            cpu[0] += 11

        async def background():
            await yielding.wait()
            transform()
            mono[0] += 20
            cpu[0] += 1000
            ready.set()

        async def app(*_):
            await asyncio.gather(provider(), background())

        log = SimpleNamespace(
            pre_call_hook=lambda: None,
            post_call_success_hook=lambda: None,
            post_call_response_headers_hook=lambda: None,
        )
        probe = TailProbe(app, log)
        probe.stages[provider.__code__] = "provider_prepare"
        probe.stages[transform.__code__] = "provider_transform"
        scope = {
            "type": "http",
            "path": "/v1/messages",
            "headers": [(b"x-r1-slot", b"1")],
        }
        with probe.active():
            await asyncio.wait_for(probe(scope, None, None), timeout=5)
        (row,) = probe.snapshot()["requests"]
        assert not row["unfinished"]
        assert [
            (name, ns)
            for name, _, _, ns in row["spans"]
            if name.startswith("provider_")
        ] == [("provider_transform", 7), ("provider_prepare", 18)]

    asyncio.run(scenario())
