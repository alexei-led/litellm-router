"""Run the G0 proxy with optional R1-only diagnostics."""

import base64
import os
import sys
from collections import deque
from contextlib import ExitStack, asynccontextmanager
from uuid import UUID

import uvicorn
from fastapi import HTTPException, Request


def create_app():
    sys.path.insert(0, "/fixture")
    from start import lifespan, proxy

    workers = int(os.getenv("R1_WORKERS", "0"))
    preflow = tail = adapter = provider = None
    provider_path = os.getenv("R1_PROVIDER") == "1"
    worker_snapshot = None
    if os.environ["R1_ARM"] == "adapter":
        from router_adapter import proxy_handler_instance as adapter

    if workers and os.getenv("R1_TAIL") == "1":
        from tail_probe import TailProbe

        tail = TailProbe(
            proxy.app, proxy.proxy_logging_obj, None if provider_path else adapter
        )
        if provider_path:
            from provider_probe import ProviderProbe

            provider = ProviderProbe(
                tail,
                proxy.proxy_logging_obj,
                match_shape=(
                    os.environ["R1_ARM"] == "baseline"
                    and os.getenv("R1_PROVIDER_SHAPE_BASELINE") == "1"
                ),
            )

    if adapter is not None:
        waits = deque(maxlen=65536)

        def observe(path, payload, ns):
            if path == "/v1/outcome":
                # Contract §7.5: bytes 33..48 are the attempt UUID. The receipt
                # came from the local service; never persist the receipt itself.
                receipt = payload["receipt"]
                raw = base64.urlsafe_b64decode(receipt + "=" * (-len(receipt) % 4))
                if len(waits) == waits.maxlen:
                    adapter.counters.inc("queue_trace_dropped")
                waits.append((str(UUID(bytes=raw[33:49])), ns))

        probe = None
        if os.getenv("R1_DIAGNOSE") == "1":
            from adapter_probe import AdapterProbe

            mode = os.getenv("R1_PREFLOW", "0")
            if (tail is not None and not provider_path) or mode in {
                "1",
                "split",
                "keepalive",
                "route-no-idle",
            }:
                from preflow_probe import PreflowProbe

                preflow = PreflowProbe(
                    adapter, trial=None if mode in {"0", "1"} else mode
                )
            probe = AdapterProbe(adapter, observe, preflow)
        elif os.environ["R1_OBSERVE"] == "1":
            adapter.queue.observe_wait = observe

        async def snapshot(samples=False, drain=True):
            if drain or probe is None:
                await adapter.drain()
            return {
                "counters": adapter.counters.snapshot(),
                "waits": list(waits) if samples else [],
            } | (probe.snapshot(samples) if probe is not None else {})

        if workers:
            worker_snapshot = snapshot
        else:

            @proxy.app.get("/r1-diagnostics")
            async def diagnostics(
                request: Request, samples: bool = False, drain: bool = True
            ):
                # Only a probe from this namespace may read diagnostics.
                if (
                    request.client is None
                    or request.client.host != os.environ["PROXY_HOST"]
                ):
                    raise HTTPException(404)
                return await snapshot(samples, drain)

    if workers:
        from worker_probe import worker_socket

        async def worker_diagnostics(*, drain, samples=False):
            body = (
                await worker_snapshot(samples=samples, drain=drain)
                if worker_snapshot
                else {}
            )
            if samples and tail is not None:
                body["tail"] = tail.snapshot()
            if samples and provider is not None:
                body["provider_loop"] = provider.lag.snapshot(samples=True)
            return body

        @asynccontextmanager
        async def serve_workers(app):
            with ExitStack() as probes:
                if provider is not None:
                    probes.enter_context(provider.active())
                if tail is not None:
                    probes.enter_context(tail.active())
                if preflow is not None:
                    probes.enter_context(preflow.active())
                async with lifespan(app) as state, worker_socket(worker_diagnostics):
                    yield state

        proxy.app.router.lifespan_context = serve_workers
    elif preflow is not None:

        @asynccontextmanager
        async def serve_preflow(app):
            # The sampler and pool hooks need the serving loop.
            with preflow.active():
                try:
                    async with lifespan(app) as state:
                        yield state
                finally:
                    await preflow.close_trial()

        proxy.app.router.lifespan_context = serve_preflow
    else:
        proxy.app.router.lifespan_context = lifespan
    return tail if tail is not None else proxy.app


if __name__ == "__main__":
    count = int(os.getenv("R1_WORKERS", "0"))
    options = {"host": os.environ["PROXY_HOST"], "port": 4000, "access_log": False}
    if count > 1:
        # The supervisor does not load the app or own an adapter queue.
        uvicorn.run("proxy:create_app", factory=True, workers=count, **options)
    else:
        uvicorn.run(create_app(), **options)
