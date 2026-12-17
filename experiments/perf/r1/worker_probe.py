"""Private per-process diagnostics for local R1 serving-worker comparisons."""

import asyncio
import json
import os
import resource
import sys
import time
from collections import Counter
from contextlib import asynccontextmanager
from pathlib import Path

DIRECTORY = Path("/tmp/r1-workers")


@asynccontextmanager
async def worker_socket(snapshot, directory=DIRECTORY):
    # A request to the shared listening port cannot select a worker reliably.
    # The socket directory is private to the container's service account.
    directory.mkdir(mode=0o700, exist_ok=True)
    path = directory / f"{os.getpid()}.sock"

    async def serve(reader, writer):
        try:
            async with asyncio.timeout(10):
                command = await reader.read(1)
                if command not in (b"D", b"S", b"T"):
                    return
                if command == b"T":
                    data = await snapshot(drain=True, samples=True)
                else:
                    data = await snapshot(drain=command == b"D")
                usage = resource.getrusage(resource.RUSAGE_SELF)
                data.update(
                    pid=os.getpid(),
                    now_unix_ns=time.time_ns(),
                    now_mono_ns=time.monotonic_ns(),
                    cpu_s=usage.ru_utime + usage.ru_stime,
                )
                writer.write(json.dumps(data).encode())
                await writer.drain()
        finally:
            writer.close()

    server = await asyncio.start_unix_server(serve, path=path)
    try:
        async with server:
            yield
    finally:
        path.unlink(missing_ok=True)


async def collect(expected, drain, directory=DIRECTORY, *, samples=False):
    paths = sorted(directory.glob("*.sock"))
    if len(paths) != expected:
        raise ValueError(f"expected {expected} serving workers, found {len(paths)}")

    async def get(path):
        reader, writer = await asyncio.open_unix_connection(path)
        try:
            writer.write(b"T" if samples else (b"D" if drain else b"S"))
            await writer.drain()
            return json.loads(await reader.read())
        finally:
            writer.close()
            await writer.wait_closed()

    async with asyncio.timeout(10):
        return await asyncio.gather(*(get(path) for path in paths))


def aggregate(workers):
    counters = Counter()
    probe_counters = Counter()
    for worker in workers:
        counters.update(worker.get("counters", {}))
        probe_counters.update(worker.get("probe_counters", {}))
    return {
        "counters": dict(counters),
        "probe_counters": dict(probe_counters),
        "queue_depth": sum(worker.get("queue_depth", 0) for worker in workers),
        "queue_in_flight": sum(worker.get("queue_in_flight", 0) for worker in workers),
        "now_unix_ns": max(worker["now_unix_ns"] for worker in workers),
        "workers": workers,
    }


async def wait_ready(expected):
    async with asyncio.timeout(90):
        while True:
            try:
                await collect(expected, drain=False)
                return
            except (OSError, ValueError, TimeoutError):
                await asyncio.sleep(0.5)


if __name__ == "__main__":
    expected = int(os.environ["R1_WORKERS"])
    command = sys.argv[1]
    if command == "ready":
        asyncio.run(wait_ready(expected))
    else:
        workers = asyncio.run(
            collect(expected, command == "drain", samples=command == "traces")
        )
        print(json.dumps(aggregate(workers)))
