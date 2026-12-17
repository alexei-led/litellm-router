"""Run local CPU profilers without modifying the regular sidecar image."""

import json
import os
import re
import shutil
import subprocess
import time
from concurrent.futures import ThreadPoolExecutor


def build_router(root, tools, *, tail=False):
    if not tail and not (tools / "py-spy/bin/py-spy").is_file():
        raise FileNotFoundError(
            "install the pinned Linux py-spy binary before the profile arm"
        )
    service = root / "src/service"
    cmd = service / "cmd/router"
    profile = root / "experiments/perf/r1/profile"
    overlay = tools / ("tail-overlay.json" if tail else "overlay.json")
    replacements = {
        str(cmd / "r1_profile_overlay.go"): str(profile / "router_overlay.go")
    }
    if tail:
        main = cmd / "main.go"
        source = main.read_text()
        edits = {
            "\tvar store state.Store": (
                '\ttail, err := newR1TailLog(os.Getenv("R1_TAIL_LOG"))\n'
                '\tif err != nil { return fmt.Errorf("open R1 tail log: %w", err) }\n'
                "\tdefer func() { result = errors.Join(result, tail.close()) }()\n"
                "\tvar store state.Store"
            ),
            "\t\tstore = redisstore.New(client)": "\t\tclient.AddHook(r1RedisHook{})\n\t\tstore = redisstore.New(client)",
            "\t\tHandler: handler,": "\t\tHandler: tail.wrap(handler),",
            "transport.Flow, transport.Now = f, deps.Now": "transport.Flow, transport.Now = r1Flow{f}, deps.Now",
        }
        for old, new in edits.items():
            if source.count(old) != 1:
                raise ValueError(
                    "router main changed; recheck the R1 tail overlay anchors"
                )
            source = source.replace(old, new, 1)
        main_overlay = tools / "tail-main.go"
        main_overlay.write_text(source)
        replacements[str(main)] = str(main_overlay)
        replacements[str(cmd / "r1_tail_overlay.go")] = str(profile / "tail_overlay.go")
    overlay.write_text(json.dumps({"Replace": replacements}))
    machine = subprocess.check_output(
        ["docker", "info", "--format", "{{.Architecture}}"], text=True
    ).strip()
    if machine not in ("aarch64", "arm64"):
        raise RuntimeError("diagnostic profile tools currently use Linux ARM64")
    binary = tools / ("router-tail" if tail else "router-profile")
    subprocess.run(
        [
            "go",
            "build",
            "-mod=readonly",
            "-trimpath",
            "-overlay",
            str(overlay),
            "-o",
            str(binary),
            "./cmd/router",
        ],
        cwd=service,
        check=True,
        env=os.environ
        | {
            "GOOS": "linux",
            "GOARCH": "arm64",
            "CGO_ENABLED": "0",
            "GOTOOLCHAIN": "local",
        },
    )
    return binary


def go_profile(compose, env, replica, seconds, filename):
    compose(
        env,
        "exec",
        "-T",
        f"router-{replica}",
        "/busybox",
        "wget",
        "-q",
        "-T",
        "55",
        "-O",
        f"/r1-timing/{filename}",
        f"http://127.0.0.1:6060/debug/pprof/profile?seconds={seconds}",
    )


class TailProfilers:
    def __init__(self, compose, env, config, out):
        self.compose, self.env, self.config, self.out = compose, env, config, out

    def preflight(self):
        for replica in (1, 2):
            go_profile(self.compose, self.env, replica, 1, "tail-check.pprof")
            (self.config / f"timing-{replica}/tail-check.pprof").unlink()

    def capture(self):
        seconds = 45
        started = time.time_ns()
        with ThreadPoolExecutor(max_workers=2) as pool:
            profiles = [
                pool.submit(
                    go_profile,
                    self.compose,
                    self.env,
                    replica,
                    seconds,
                    "tail.cpu.pprof",
                )
                for replica in (1, 2)
            ]
            for profile in profiles:
                profile.result()
        for replica in (1, 2):
            shutil.copyfile(
                self.config / f"timing-{replica}/tail.cpu.pprof",
                self.out / f"router-{replica}.tail.cpu.pprof",
            )
        (self.out / "tail-profile-window.json").write_text(
            json.dumps(
                {
                    "started_unix_ns": started,
                    "finished_unix_ns": time.time_ns(),
                    "requested_seconds": seconds,
                }
            )
            + "\n"
        )


class Profilers:
    def __init__(self, compose, env, config, out):
        self.compose, self.env = compose, env
        self.bind_dir = config / "timing-1"
        self.out = out
        proxy = compose(env, "ps", "--quiet", "litellm-1", capture=True).strip()
        provider = compose(env, "ps", "--quiet", "fake-provider", capture=True).strip()
        image = subprocess.check_output(
            ["docker", "inspect", "--format", "{{.Image}}", provider], text=True
        ).strip()
        py_spy = config.parent / "r1-diag-tools/py-spy/bin/py-spy"
        self.py_spy = [
            "docker",
            "run",
            "--rm",
            "--pull",
            "never",
            "--network",
            "none",
            "--pid",
            f"container:{proxy}",
            "--user",
            "0",
            "--read-only",
            "--cap-drop",
            "ALL",
            "--cap-add",
            "SYS_PTRACE",
            "--security-opt",
            "no-new-privileges:true",
            "--security-opt",
            "seccomp=unconfined",
            "--mount",
            f"type=bind,src={py_spy},dst=/py-spy,readonly",
            "--mount",
            f"type=bind,src={self.bind_dir},dst=/out",
            "--entrypoint",
            "/py-spy",
            image,
        ]

    def go_profile(self, seconds, filename):
        go_profile(self.compose, self.env, 1, seconds, filename)

    def preflight(self):
        subprocess.run(
            self.py_spy + ["dump", "--pid", "1"],
            timeout=20,
            check=True,
            stdout=subprocess.DEVNULL,
        )
        self.go_profile(1, "check.pprof")
        (self.bind_dir / "check.pprof").unlink()

    def capture(self):
        started = time.time_ns()
        # The pre-flow arm needs active-sample shares, so it drops --idle and
        # writes folded stacks (weights are counts, not CPU time).
        preflow = self.env.get("R1_PREFLOW", "0") != "0"
        python_out = "litellm-1.cpu.raw" if preflow else "litellm-1.cpu.svg"
        with ThreadPoolExecutor(max_workers=2) as pool:
            go = pool.submit(self.go_profile, 45, "router-1.cpu.pprof")
            python = pool.submit(
                subprocess.run,
                self.py_spy
                + [
                    "record",
                    "--pid",
                    "1",
                    "--duration",
                    "45",
                    "--rate",
                    "99",
                    "--nonblocking",
                    *([] if preflow else ["--idle"]),
                    "--format",
                    "raw" if preflow else "flamegraph",
                    "-o",
                    f"/out/{python_out}",
                ],
                check=True,
                timeout=65,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=True,
            )
            output = python.result().stdout
            go.result()
        counts = re.search(r"Samples: (\d+) Errors: (\d+)", output)
        for name in ("router-1.cpu.pprof", python_out):
            shutil.copyfile(self.bind_dir / name, self.out / name)
        (self.out / "profile-window.json").write_text(
            json.dumps(
                {
                    "started_unix_ns": started,
                    "finished_unix_ns": time.time_ns(),
                    "requested_seconds": 45,
                    "py_spy": "0.4.1",
                    "rate_hz": 99,
                    "samples": int(counts[1]) if counts else None,
                    "sample_errors": int(counts[2]) if counts else None,
                }
            )
            + "\n"
        )
