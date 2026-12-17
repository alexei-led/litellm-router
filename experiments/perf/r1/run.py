"""Run paired R1 arms against an isolated local Compose project."""

import argparse
import asyncio
import csv
import gzip
import json
import os
import platform
import re
import subprocess
import time
from collections import Counter
from datetime import UTC, datetime
from pathlib import Path

import httpx
from diagnose import fixture_snapshot, response_error, transport_error, window_counts
from mix import LANES, STEPS, Mix
from profilers import Profilers, TailProfilers, build_router

ROOT = Path(__file__).resolve().parents[3]
DEPLOY = ROOT / "deploy/compose"
R1 = ROOT / "experiments/perf/r1"
COMPOSE = [
    "docker",
    "compose",
    "-f",
    str(DEPLOY / "compose.yaml"),
    "-f",
    str(R1 / "compose.yaml"),
]
TIMING = "/r1-timing/events.tsv"
REPLICAS = (1, 2)
GATE_ARMS = (
    ("run1-baseline", "baseline", False),
    ("run1-adapter", "adapter", False),
    ("run2-adapter", "adapter", False),
    ("run2-baseline", "baseline", False),
    ("timing-adapter", "adapter", True),
)
GATE_NAMES = frozenset(name for name, _, _ in GATE_ARMS)
PREFLOW_MODES = {
    "diag-preflow": "1",
    "diag-preflow-split": "split",
    "diag-preflow-keepalive": "keepalive",
    "diag-preflow-route-no-idle": "route-no-idle",
}
TAIL_ARMS = {"diag-tail-baseline", "diag-tail-adapter"}
SHAPED_BASELINE = "diag-provider-shaped-baseline"
PROVIDER_ARMS = {"diag-provider-baseline", "diag-provider-adapter", SHAPED_BASELINE}
WORKER_ARMS = (
    {
        f"diag-workers-{count}-{arm}": (count, arm)
        for count in (2, 4)
        for arm in ("baseline", "adapter")
    }
    | {SHAPED_BASELINE: (2, "baseline")}
    | {
        f"diag-{kind}-{arm}": (2, arm)
        for kind in ("tail", "provider")
        for arm in ("baseline", "adapter")
    }
)
CACHED_ARMS = PREFLOW_MODES.keys() | WORKER_ARMS.keys()
PROFILE_ARMS = frozenset({"diag-profile", "diag-reuse-adapter"}) | PREFLOW_MODES.keys()
REUSE_ARMS = frozenset({"diag-reuse-baseline", "diag-reuse-adapter"}) | CACHED_ARMS
FIELDS = (
    "tick",
    "session",
    "step",
    "point",
    "bytes",
    "late_ns",
    "elapsed_ns",
    "status",
    "decision",
)


def cmd(*args, env=None, capture=False):
    return subprocess.run(
        args,
        cwd=DEPLOY,
        env=env,
        check=True,
        text=True,
        stdout=subprocess.PIPE if capture else None,
    ).stdout


def compose(env, *args, capture=False):
    project = "r1-diagnose" if env.get("R1_DIAGNOSE") == "1" else "r1"
    overlay = (
        "compose-tail.yaml" if env.get("R1_TAIL") == "1" else "compose-profile.yaml"
    )
    profile = ("-f", str(R1 / overlay)) if env.get("R1_PROFILE_BINARY") else ()
    return cmd(*COMPOSE, *profile, "-p", project, *args, env=env, capture=capture)


def prepare(directory):
    # Docker Desktop cannot bind-mount the harness scratch directory.
    config = DEPLOY / "state" / ("r1-" + directory.name)
    catalog_dir = config / "catalog"
    config.mkdir(parents=True, mode=0o700)
    catalog_dir.mkdir()
    src = (DEPLOY / "litellm/config.yaml").read_text()
    callback = "    - router_adapter.proxy_handler_instance\n"
    if src.count(callback) != 1:
        raise ValueError("expected one adapter callback in the G0 config")
    (config / "baseline.yaml").write_text(src.replace(callback, ""))
    (config / "adapter.yaml").write_text(src)
    catalog = json.loads((DEPLOY / "router/catalogs/tenant-a.json").read_text())
    catalog["policy"]["reviewEveryRequests"] = STEPS
    catalog["classifier"] = {"active": "ollama"}
    # Hold the fake upstream and native model fixed across both arms.
    for tier in catalog["routes"]:
        catalog["routes"][tier] = catalog["routes"]["low"]
    catalog["fallbacks"] = {}
    (catalog_dir / "tenant-a.json").write_text(json.dumps(catalog))
    return config


def worker_probe(env, replica, operation):
    return compose(
        env,
        "exec",
        "-T",
        f"litellm-{replica}",
        "python",
        "-B",
        "/r1/worker_probe.py",
        operation,
        capture=True,
    )


def diagnostics(env, samples=False, drain=True):
    if env.get("R1_WORKERS", "0") != "0":
        operation = "traces" if samples else ("drain" if drain else "snapshot")
        return [
            json.loads(worker_probe(env, replica, operation)) for replica in REPLICAS
        ]
    suffix = f"?samples={str(samples).lower()}&drain={str(drain).lower()}"
    script = (
        "import os, urllib.request; "
        f"print(urllib.request.urlopen('http://' + os.environ['PROXY_HOST'] + ':4000/r1-diagnostics{suffix}', timeout=10).read().decode())"
    )
    return [
        json.loads(
            compose(
                env, "exec", "-T", f"litellm-{i}", "python", "-c", script, capture=True
            )
        )
        for i in REPLICAS
    ]


def adapter_snapshot(env):
    snapshots: dict[str, object] = {"sample_start_ns": time.monotonic_ns()}
    try:
        snapshots["adapter"] = diagnostics(env, drain=False)
    except (subprocess.CalledProcessError, ValueError) as error:
        snapshots["adapter_error"] = type(error).__name__
    script = """
import json, urllib.request
result = {}
for name, url in (
    ('metrics', 'http://127.0.0.1:8787/metrics'),
    ('classifier', 'http://127.0.0.1:11434/_fixture/counts'),
):
    try:
        with urllib.request.urlopen(url, timeout=2) as response:
            result[name] = response.read().decode()
    except OSError as error:
        result[name + '_error'] = type(error).__name__
print(json.dumps(result))
"""
    for i in REPLICAS:
        try:
            snapshots[f"router-{i}"] = json.loads(
                compose(
                    env,
                    "exec",
                    "-T",
                    f"litellm-{i}",
                    "python",
                    "-c",
                    script,
                    capture=True,
                )
            )
        except (subprocess.CalledProcessError, ValueError) as error:
            snapshots[f"router-{i}_error"] = type(error).__name__
    try:
        snapshots["redis_commandstats"] = compose(
            env,
            "exec",
            "-T",
            "redis",
            "redis-cli",
            "--tls",
            "--cacert",
            "/cert.pem",
            "--raw",
            "INFO",
            "commandstats",
            capture=True,
        ).splitlines()
    except subprocess.CalledProcessError as error:
        snapshots["redis_error"] = type(error).__name__
    snapshots["sample_end_ns"] = time.monotonic_ns()
    return snapshots


async def load(target, out, namespace, phases, env, adapter, observed, profiler=None):
    diagnose = env.get("R1_DIAGNOSE") == "1"
    mix = Mix(namespace, claude_shape=not diagnose)
    observe_workers = env.get("R1_WORKERS", "0") != "0"
    errors = []

    def snapshot():
        result = fixture_snapshot(compose, env)
        if adapter or observe_workers:
            result["sidecars"] = adapter_snapshot(env)
        return result

    async def wait_until(deadline):
        delay = (deadline - time.monotonic_ns()) / 1e9
        if delay > 0:
            await asyncio.sleep(delay)

    async def snapshot_at(deadline):
        await wait_until(deadline)
        return await asyncio.to_thread(snapshot)

    async def profile_at(deadline, capture):
        await wait_until(deadline)
        try:
            await asyncio.to_thread(capture)
        except (OSError, subprocess.SubprocessError) as error:
            (out / "profile-error.json").write_text(
                json.dumps({"error": type(error).__name__}) + "\n"
            )

    async def mid_window_samples(origin):
        return [
            await snapshot_at(origin + seconds * 1_000_000_000) for seconds in (20, 40)
        ]

    async with httpx.AsyncClient(
        trust_env=False, timeout=20, limits=httpx.Limits(max_connections=None)
    ) as client:

        async def send(tick, request, scheduled):
            started = time.monotonic_ns()
            decision = ""
            reply = None
            headers = {
                "Content-Type": "application/json",
                "Anthropic-Version": "2023-06-01",
                "X-Claude-Code-Session-Id": request.session,
            }
            if diagnose and tick >= 0:
                headers["X-R1-Slot"] = str(tick)
            try:
                reply = await client.post(
                    target + "/v1/messages", content=request.body, headers=headers
                )
                finished = time.monotonic_ns()
                status = reply.status_code
                decision = reply.headers.get("x-router-decision", "")
                if status == 200:
                    content = reply.json()["content"]
                    if content[0]["text"] != "served A":
                        status = "unexpected_provider"
            except (
                httpx.HTTPError,
                ValueError,
                KeyError,
                IndexError,
                TypeError,
            ) as error:
                finished = time.monotonic_ns()
                status = type(error).__name__
                if diagnose and tick >= 0 and reply is None:
                    errors.append(transport_error(tick, error))
            if diagnose and tick >= 0 and reply is not None and status != 200:
                errors.append(response_error(tick, reply, status))
            return (
                tick,
                request.session,
                request.step,
                request.point,
                len(request.body),
                started - scheduled,
                finished - started,
                status,
                decision,
            )

        tick = -LANES * STEPS
        for index, (rate, count) in enumerate(phases):
            jobs = []
            measure = diagnose and index > 0
            before = snapshot() if measure else None
            origin = time.monotonic_ns() + 50_000_000
            end_sample = (
                asyncio.create_task(snapshot_at(origin + count * 1_000_000_000 // rate))
                if measure
                else None
            )
            samples = (
                asyncio.create_task(mid_window_samples(origin))
                if measure and (adapter or observe_workers)
                else None
            )
            profile_task = (
                asyncio.create_task(
                    profile_at(origin + 5_000_000_000, profiler.capture)
                )
                if measure and profiler is not None
                else None
            )
            for slot in range(count):
                request = mix.at(tick)
                if request is not None:
                    scheduled = origin + slot * 1_000_000_000 // rate
                    delay = (scheduled - time.monotonic_ns()) / 1e9
                    if delay > 0:
                        await asyncio.sleep(delay)
                    jobs.append(asyncio.create_task(send(tick, request, scheduled)))
                tick += 1
            rows = await asyncio.gather(*jobs)
            if index:
                with gzip.open(out / f"phase-{index}.csv.gz", "xt", newline="") as f:
                    writer = csv.writer(f)
                    writer.writerow(FIELDS)
                    writer.writerows(rows)
                print(
                    out.name, rate, "rps", Counter(row[7] for row in rows), flush=True
                )
            if adapter or observe_workers:
                # Capture each rate separately after its callbacks finish.
                await asyncio.sleep(2)
                snapshots = diagnostics(
                    env, samples=observed and index == len(phases) - 1
                )
                (out / f"diagnostics-{index}.json").write_text(json.dumps(snapshots))
            if end_sample is not None:
                summary = window_counts(rows, origin, rate, count) | {
                    "before": before,
                    "window_end": await end_sample,
                    "after_drain": snapshot(),
                }
                if samples is not None:
                    summary["mid_window"] = await samples
                if profile_task is not None:
                    await profile_task
                (out / f"window-{index}.json").write_text(
                    json.dumps(summary, indent=2) + "\n"
                )
                with gzip.open(out / f"errors-{index}.jsonl.gz", "wt") as stream:
                    stream.writelines(json.dumps(row) + "\n" for row in errors)
                errors.clear()


def run_arm(
    directory,
    config,
    name,
    arm,
    phases,
    observed,
    *,
    diagnose=False,
    backlog=None,
    reuse=False,
    profile_binary=None,
):
    out = directory / name
    out.mkdir()
    for i in REPLICAS:
        trace_dir = config / f"timing-{i}"
        trace_dir.mkdir(exist_ok=True)
        trace_dir.chmod(0o777)  # Non-root container writes under the private parent.
        (trace_dir / "events.tsv").unlink(missing_ok=True)
        (trace_dir / "tail.tsv").unlink(missing_ok=True)
    timing = observed and name not in PROVIDER_ARMS
    workers = 2 if name in GATE_NAMES else WORKER_ARMS.get(name, (0, arm))[0]
    # A stopped diagnosis project retains its networks as well as its volume.
    first_subnet = 230 if diagnose else 232
    env = os.environ | {
        "PROXY_1_SUBNET": f"172.31.{first_subnet}.0/24",
        "PROXY_1_ADDRESS": f"172.31.{first_subnet}.2",
        "PROXY_2_SUBNET": f"172.31.{first_subnet + 1}.0/24",
        "PROXY_2_ADDRESS": f"172.31.{first_subnet + 1}.2",
        "CLASSIFIER_DELAY_MS": "150",
        "R1_CONFIG_DIR": str(config),
        "R1_ARM": arm,
        "R1_DIAGNOSE": str(int(diagnose)),
        "R1_FIXTURE_BACKLOG": str(backlog) if backlog is not None else "",
        "R1_REUSE_UPSTREAM": str(int(reuse)),
        "R1_PROFILE_BINARY": str(profile_binary) if profile_binary is not None else "",
        "R1_PREFLOW": PREFLOW_MODES.get(name, "0"),
        "R1_WORKERS": str(workers),
        "R1_TAIL": str(int(name in TAIL_ARMS | PROVIDER_ARMS)),
        "R1_PROVIDER": str(int(name in PROVIDER_ARMS)),
        "R1_PROVIDER_SHAPE_BASELINE": str(int(name == SHAPED_BASELINE)),
        "R1_OBSERVE": "1" if observed else "0",
        "R1_TIMING_LOG": TIMING if timing else "",
    }
    try:
        compose(
            env,
            "up",
            "-d",
            "--pull",
            "never",
            *(["--no-build"] if name in CACHED_ARMS | GATE_NAMES else []),
            "--force-recreate",
            "--wait",
            "--wait-timeout",
            "180",
        )
        if workers:
            for replica in REPLICAS:
                worker_probe(env, replica, "ready")
        address = compose(env, "port", "ingress", "8080", capture=True).strip()
        if not re.fullmatch(r"127\.0\.0\.1:[0-9]+", address):
            raise ValueError("expected loopback Compose ingress")
        profiler = None
        if profile_binary is not None:
            factory = TailProfilers if name in TAIL_ARMS else Profilers
            profiler = factory(compose, env, config, out)
        if profiler is not None:
            profiler.preflight()
        asyncio.run(
            load(
                "http://" + address,
                out,
                name,
                phases,
                env,
                arm == "adapter",
                observed,
                profiler,
            )
        )
        if name in PROVIDER_ARMS:
            script = (
                "import urllib.request; "
                "print(urllib.request.urlopen('http://127.0.0.1:8000/_fixture/r1-provider-traces', timeout=10).read().decode())"
            )
            collected = compose(
                env, "exec", "-T", "fake-provider", "python", "-c", script, capture=True
            )
            (out / "provider-traces.json").write_text(collected)
    finally:
        compose(env, "stop")
    if diagnose:
        logs = compose(
            env, "logs", "--no-color", "--no-log-prefix", "ingress", capture=True
        )
        (out / "ingress-errors.jsonl").write_text(
            "".join(
                line.removeprefix("r1-ingress ") + "\n"
                for line in logs.splitlines()
                if line.startswith("r1-ingress ")
            )
        )
        sizes = re.findall(r"^r1-accept-backlog (\d+)$", logs, re.MULTILINE)
        (out / "fixture-settings.json").write_text(
            json.dumps(
                {
                    "requested_backlog": backlog,
                    "reuse_upstream": reuse,
                    "ingress_accept_backlog": int(sizes[-1]) if sizes else None,
                },
                indent=2,
            )
            + "\n"
        )
    if arm == "adapter":
        for i in REPLICAS:
            service = f"router-{i}"
            container = compose(
                env, "ps", "--all", "--quiet", service, capture=True
            ).strip()
            if not container:
                raise RuntimeError(f"{service} container not found after stop")
            status = cmd(
                "docker",
                "inspect",
                "--format",
                "{{.State.Status}} {{.State.ExitCode}}",
                container,
                capture=True,
            ).strip()
            if status != "exited 0":
                raise RuntimeError(f"{service} did not exit cleanly: {status}")
            if timing:
                compose(env, "cp", f"{service}:{TIMING}", str(out / f"timing-{i}.tsv"))
            if name == "diag-tail-adapter":
                compose(
                    env,
                    "cp",
                    f"{service}:/r1-timing/tail.tsv",
                    str(out / f"tail-{i}.tsv"),
                )
            logs = compose(
                env, "logs", "--no-color", "--no-log-prefix", service, capture=True
            )
            with gzip.open(out / f"records-{i}.jsonl.gz", "xt") as f:
                f.writelines(
                    line + "\n"
                    for line in logs.splitlines()
                    if line.startswith('{"type":')
                )
            summaries = re.findall(r"timing log closed.*dropped=(\d+)", logs)
            if summaries != (["0"] if timing else []):
                raise RuntimeError(
                    f"{service} did not report a clean timing log: {summaries}"
                )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new output directory")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument(
        "--smoke", action="store_true", help="short fixture and timing overhead check"
    )
    mode.add_argument(
        "--diagnose",
        action="store_true",
        help="baseline capacity sweeps, or a single 200 rps window with --only",
    )
    parser.add_argument(
        "--only", nargs="+", help="run only these arms (rerun after an invalid arm)"
    )
    args = parser.parse_args()
    if args.smoke:
        phases = [(50, LANES * STEPS), (20, 600)]
        arms = [
            ("smoke-baseline", "baseline", False),
            ("smoke-unobserved", "adapter", False),
            ("smoke-observed", "adapter", True),
        ]
    elif args.diagnose:
        phases = [(50, LANES * STEPS), *((rate, rate * 60) for rate in (100, 150, 200))]
        arms = [
            ("diag-default", "baseline", False),
            ("diag-backlog", "baseline", False),
        ]
        if args.only:
            arms.extend(
                [
                    ("diag-profile", "adapter", True),
                    ("diag-reuse-baseline", "baseline", False),
                    ("diag-reuse-adapter", "adapter", True),
                    *((name, "adapter", True) for name in PREFLOW_MODES),
                    *(
                        (name, arm, name in TAIL_ARMS | PROVIDER_ARMS)
                        for name, (_, arm) in WORKER_ARMS.items()
                    ),
                ]
            )
    else:
        phases = [(50, LANES * STEPS), (50, 50 * 600), (200, 200 * 120)]
        arms = GATE_ARMS
    if args.only:
        unknown = sorted(set(args.only) - {name for name, _, _ in arms})
        if unknown:
            parser.error(f"unknown --only arms: {', '.join(unknown)}")
        arms = [arm for arm in arms if arm[0] in args.only]

    directory = args.output.resolve()
    directory.mkdir()
    config = prepare(directory)
    cmd(str(DEPLOY / "scripts/init.sh"), "--redis-tls")
    env = os.environ | {
        "R1_CONFIG_DIR": str(config),
        "R1_ARM": "adapter",
        "R1_DIAGNOSE": str(int(args.diagnose)),
        "R1_FIXTURE_BACKLOG": "",
        "R1_PROFILE_BINARY": "",
    }
    # The full gate and cached diagnostic arms never resolve base images during a run.
    if any(name not in CACHED_ARMS | GATE_NAMES for name, _, _ in arms):
        compose(env, "build", "router-1")
    profile_binary = (
        build_router(ROOT, DEPLOY / "state/r1-diag-tools")
        if any(name in PROFILE_ARMS for name, _, _ in arms)
        else None
    )
    tail_binary = (
        build_router(ROOT, DEPLOY / "state/r1-diag-tools", tail=True)
        if any(name == "diag-tail-adapter" for name, _, _ in arms)
        else None
    )
    profile_phases = [(50, LANES * STEPS), (200, 12_000)]
    manifest = {
        "started_utc": datetime.now(UTC).isoformat(),
        "host": platform.platform(),
        "python": platform.python_version(),
        "httpx": httpx.__version__,
        "commit": cmd("git", "rev-parse", "HEAD", capture=True).strip(),
        "docker": cmd(
            "docker", "version", "--format", "{{.Server.Version}}", capture=True
        ).strip(),
    }
    if args.diagnose:
        manifest["arms"] = {
            name: profile_phases if name in (PROFILE_ARMS | REUSE_ARMS) else phases
            for name, _, _ in arms
        }
    (directory / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")
    for name, arm, observed in arms:
        run_arm(
            directory,
            config,
            name,
            arm,
            profile_phases if name in (PROFILE_ARMS | REUSE_ARMS) else phases,
            observed,
            diagnose=args.diagnose,
            backlog=256
            if name in (PROFILE_ARMS | REUSE_ARMS | {"diag-backlog"})
            else None,
            reuse=name in REUSE_ARMS or name in GATE_NAMES,
            profile_binary=(
                tail_binary
                if name == "diag-tail-adapter"
                else profile_binary
                if name in PROFILE_ARMS
                else None
            ),
        )


if __name__ == "__main__":
    main()
