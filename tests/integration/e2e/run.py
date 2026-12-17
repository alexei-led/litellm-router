"""Run headless Claude Code against the fake stack or an approved work stack."""

import argparse
import json
import os
import shlex
import signal
import subprocess
import sys
from contextlib import contextmanager, nullcontext, suppress
from decimal import Decimal, InvalidOperation
from pathlib import Path
from tempfile import TemporaryDirectory
from time import monotonic
from uuid import uuid4

from tests.integration.drivers.litellm_compose import COMPOSE, ROOT, LiteLLMCompose

from .evidence import Evidence, Failed, check_scope, report, require, reset
from .observe import tool_hash
from .scenarios import SCENARIOS, script


@contextmanager
def local_stack():
    project = f"router-e2e-{uuid4().hex[:10]}"
    stack = LiteLLMCompose()
    # Do not inherit any live override, project, or credentials.
    stack.env = {
        k: v
        for k, v in os.environ.items()
        if k
        in ("PATH", "HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "TMPDIR")
        or k
        in ("PROXY_1_SUBNET", "PROXY_1_ADDRESS", "PROXY_2_SUBNET", "PROXY_2_ADDRESS")
    }
    stack.env.update(
        COMPOSE_PROJECT_NAME=project,
        COMPOSE_FILE=os.pathsep.join(
            str(p / "compose.yaml")
            for p in (
                COMPOSE,
                ROOT / "tests/integration",
                Path(__file__).parent.resolve(),
            )
        ),
    )
    try:
        stack.start(control=False)
        yield stack, project
    finally:
        # The project and its Postgres volume belong only to this invocation.
        stack.compose("down", "--volumes", timeout=90)


def local_launcher(stack, home: Path, alias: str, agent: bool):
    require(stack.ingress.startswith("http://127.0.0.1:"), "non-loopback fixture")
    env = dict(
        PATH=os.environ["PATH"],
        HOME=str(home),
        TMPDIR=str(home),
        CLAUDE_CONFIG_DIR=str(home / "config"),
        ANTHROPIC_BASE_URL=stack.ingress,
        ANTHROPIC_API_KEY="fixture-client-api-key",
        CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1",
        CLAUDE_CODE_MAX_OUTPUT_TOKENS="4096",
        ANTHROPIC_DEFAULT_HAIKU_MODEL=alias,
        ANTHROPIC_SMALL_FAST_MODEL=alias,
        CLAUDE_CODE_SUBAGENT_MODEL=alias,
    )
    # --bare removes the Agent tool even with an explicit --agents definition.
    return (["claude"] if agent else ["claude", "--bare"]), env


def check_stream(output, session, ask):
    success = False
    compact = False
    pending = {}
    completed = {}
    salt = str(session).encode()
    tools: dict[str, set[str]] = {"": set()}
    messages = set()
    for line in output.splitlines():
        event = json.loads(line)
        kind = event["type"]
        require(
            kind != "error"
            and not event.get("error")
            and event.get("subtype") != "api_retry",
            "CLI error or retry",
        )
        if kind == "result":
            require(
                event["session_id"] == str(session)
                and event["subtype"] == "success"
                and event["is_error"] is False,
                "unsuccessful CLI result or wrong session",
            )
            success = True
        if kind == "system" and event.get("subtype") == "compact_boundary":
            compact = True
        if kind not in ("user", "assistant"):
            continue
        msg = event["message"]
        owner = ""
        if kind == "assistant":
            messages.add(msg["id"])
            parent = event.get("parent_tool_use_id")
            owner = tool_hash(salt, "Agent", parent) if parent else ""
            tools.setdefault(owner, set())
        if isinstance(msg["content"], str):
            continue
        for block in msg["content"]:
            if block["type"] == "tool_use":
                key = block["id"]
                require(
                    kind == "assistant"
                    and key
                    and key not in pending
                    and key not in completed,
                    "unexpected or duplicate tool ID",
                )
                pending[key] = block["name"]
                tools[owner].add(tool_hash(salt, block["name"], key))
            if block["type"] == "tool_result":
                key = block["tool_use_id"]
                require(
                    kind == "user" and key in pending and not block.get("is_error"),
                    "unexpected or failed tool result",
                )
                completed[key] = pending.pop(key)
    require(success and not pending, "missing CLI result or unpaired tool IDs")
    require(
        compact if ask.prompt == "/compact" else messages,
        "missing compact boundary or assistant message",
    )
    require(
        not ask.tool or ask.tool in completed.values(), "requested tool did not run"
    )
    return len(messages), tools


def launch(command, env, repo, evidence):
    deadline = monotonic() + 300
    with subprocess.Popen(
        command,
        cwd=repo,
        env=env,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
    ) as proc:
        try:
            while True:
                try:
                    output, _ = proc.communicate(timeout=1)
                    break
                except subprocess.TimeoutExpired:
                    require(monotonic() < deadline, "launcher timed out")
                    evidence.remaining()
        except BaseException:
            # A launcher can exit before the child holding its pipe open.
            with suppress(ProcessLookupError):
                os.killpg(proc.pid, signal.SIGKILL)
            raise
    require(proc.returncode == 0, f"launcher exit {proc.returncode}; output withheld")
    return output


def check_tools(requests, previous, completed):
    # The next provider must see exactly the pairs completed so far. Verify
    # each tool result at the request carrying it, not just the last snapshot.
    seen = previous
    for _, decision, post in requests:
        results = set(post["results"])
        require(not results.intersection(seen), "repeated tool result")
        if results:
            require(
                decision["point"] in ("continuation", "review", "escalation"),
                "unexpected tool-result point",
            )
        forwarded = tuple(post["tools"])
        require(
            forwarded[: len(seen)] == seen and set(forwarded[len(seen) :]) == results,
            "lost or changed tool history",
        )
        seen = forwarded
    require(
        set(seen[len(previous) :]) == completed,
        "CLI and provider tool IDs differ",
    )
    return seen


def trailing_system_after_user(roles):
    end = len(roles)
    while end and roles[end - 1] == "system":
        end -= 1
    return end < len(roles) and end > 0 and roles[end - 1] == "user"


def check_agent(step, tools, main):
    # Claude Code may acknowledge the Agent tool before the child runs.
    # Non-bare sessions can open with a harness-only continuation (§6).
    require(
        step[0][1]["point"] in ("new_ask", "continuation")
        and step[0][1]["scope_hash"] == main
        and step[-1][1]["scope_hash"] == main,
        "missing main agent scope",
    )
    parents = [r for r in step if r[1]["scope_hash"] == main]
    children = [r for r in step if r[1]["scope_hash"] != main]
    require(
        main
        and children
        and children[0][1]["point"] == "spawn"
        and len({d["scope_hash"] for _, d, _ in children}) == 1
        and sum(d["point"] == "spawn" for _, d, _ in step) == 1,
        "missing distinct child spawn",
    )
    owners = tools.keys() - {""}
    require(len(owners) == 1 and owners <= tools[""], "missing CLI Agent parent")
    check_tools(parents, (), tools[""])
    check_tools(children, (), tools[owners.pop()])


def check_cross(steps, local):
    scope = steps[0][0][1]["scope_hash"]
    providers = []
    for step in steps:
        provider, decision, _ = step[0]
        require(
            decision["point"] == "new_ask"
            and all(
                d["scope_hash"] == scope and not reset(d) and p == provider
                for p, d, _ in step
            ),
            "missing new ask or broken anchor",
        )
        providers.append(provider)
    require(
        any(
            post["results"] and (not local or post["thinking"])
            for _, _, post in steps[0][1:]
        ),
        "Read loop not observed",
    )
    if local:
        require(
            providers[0] != providers[1] and providers[2] == providers[0],
            "missing fixture round trip",
        )
    elif len(set(providers)) < 2:
        print("SURPRISE: no provider move; not cross-provider evidence")


def compact_tools(step, previous):
    # Compaction may drop complete pairs, but it cannot invent or reorder them.
    forwarded = ()
    for _, _, post in step:
        forwarded = tuple(post["tools"])
        selected = set(forwarded)
        require(
            tuple(key for key in previous if key in selected) == forwarded,
            "changed tool history at compaction",
        )
    return forwarded


def check_compaction(steps):
    before = steps[0][0][1]["scope_hash"]
    after = steps[-1][0][1]
    require(
        after["scope_hash"] == before and after["point"] == "new_ask" and reset(after),
        "first main ask did not reset after compaction",
    )


def run_scenario(name, stack, launcher, catalog, evidence):
    scenario = SCENARIOS[name]
    alias = scenario.alias
    session = evidence.session()
    history = {}
    steps = []
    previous = ()
    compacted = False
    main_scope = stack.scope_hash(session) if stack else None
    print(
        f"\n{name} ({alias})\nturn\tactivity\ttier\tmode\tmodel\tprovider\teffort\treason\tstatus\tUSD\tnotes",
        flush=True,
    )
    with TemporaryDirectory(prefix="router-e2e-") as directory:
        home = Path(directory).resolve()
        repo = home / "cart"
        repo.mkdir()
        subprocess.run(
            ["git", "init", "-q"],
            cwd=repo,
            env={"PATH": os.environ["PATH"], "HOME": str(home)},
            check=True,
        )
        (repo / "cart.py").write_text(
            "def total(prices):\n    return sum(prices) - 1\n", encoding="utf-8"
        )
        agent = name == "subagent"
        prefix, env = (
            local_launcher(stack, home, alias, agent)
            if stack
            else (shlex.split(launcher), None)
        )
        tools = "Read,Agent" if agent else "Read"
        for n, ask in enumerate(scenario.asks, 1):
            remaining = evidence.remaining()
            require(remaining > 0, "no budget left")
            if stack:
                script(stack, ask, repo)
            command = [
                *prefix,
                "-p",
                ask.prompt,
                "--verbose",
                "--output-format",
                "stream-json",
                "--model",
                alias,
                "--restricted",
                "--strict-mcp-config",
                "--tools",
                tools,
                "--allowedTools",
                tools,
                "--max-budget-usd",
                str(remaining),
                "--session-id" if n == 1 else "--resume",
                str(session),
            ]
            if agent:
                command += [
                    "--agents",
                    json.dumps(
                        {
                            "fixture": {
                                "description": "Inspect cart",
                                "prompt": "Explain cart.py.",
                                "tools": ["Read"],
                            }
                        }
                    ),
                ]
            output = launch(command, env, repo, evidence)
            count, pairs = check_stream(output, session, ask)
            joined = evidence.collect(session, count)
            step = []
            for index, (row, decision, post) in enumerate(joined, 1):
                scope = check_scope(
                    decision,
                    None if agent else main_scope,
                    session,
                    evidence.scopes,
                    agent=agent,
                )
                if main_scope is None:
                    main_scope = scope
                provider = report(
                    f"{n}.{index}",
                    ask,
                    alias,
                    catalog,
                    row,
                    decision,
                    post,
                    history,
                    fixture=bool(stack),
                )
                step.append((provider, decision, post))
            steps.append(step)
            if agent:
                check_agent(step, pairs, main_scope)
                if stack:
                    parent = step[0][1]
                    child = next(d for _, d, _ in step if d["point"] == "spawn")
                    require(
                        all(
                            trailing_system_after_user(post.get("ingress_roles", []))
                            for _, d, post in step
                            if d is parent or d is child
                        ),
                        "missing trailing system at ingress",
                    )
                    require(
                        parent["point"] == "new_ask"
                        and all(
                            d["rating"]
                            and d["rating"].get("act") == ask.activity
                            and d["primary_reason"] != "classifier_unavailable"
                            for d in (parent, child)
                        ),
                        "parent or child was not rated",
                    )
            elif ask.prompt == "/compact":
                compact_tools(step, previous)
                compacted = True
            else:
                require(pairs.keys() == {""}, "unexpected CLI subagent")
                if compacted:
                    previous = compact_tools(step[:1], previous)
                    compacted = False
                previous = check_tools(step, previous, pairs[""])
    if name == "long":
        check_compaction(steps)
    if name == "cross":
        check_cross(steps, bool(stack))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--local", action="store_true")
    mode.add_argument("--live", action="store_true")
    parser.add_argument("--launcher", default="claude-llm work")
    parser.add_argument("--catalog", type=Path)
    parser.add_argument("--max-usd", default="5")
    parser.add_argument("scenario", choices=[*SCENARIOS, "all"])
    args = parser.parse_args(argv)
    if args.live and not args.catalog:
        parser.error("--live requires --catalog")
    try:
        limit = Decimal(args.max_usd)
        require(limit.is_finite() and limit > 0, "invalid --max-usd")
        path = (
            ROOT / "tests/integration/catalog/tenant-a.json"
            if args.local
            else args.catalog
        )
        catalog = json.loads(path.read_text(encoding="utf-8"))
        names = SCENARIOS if args.scenario == "all" else [args.scenario]
        missing = sorted(
            {SCENARIOS[name].alias for name in names} - catalog["aliasDefaults"].keys()
        )
        require(not missing, "missing catalog aliases: " + ", ".join(missing))

        with (
            local_stack()
            if args.local
            else nullcontext((None, "router-live-work")) as (stack, project)
        ):
            evidence = Evidence(project, args.local, limit)
            try:
                for name in names:
                    run_scenario(name, stack, args.launcher, catalog, evidence)
                total = evidence.finish()
            except Exception:
                if evidence.sessions:
                    try:
                        observed = evidence.observed_spend()
                        excess = "; exceeds --max-usd" if observed > limit else ""
                        print(
                            f"Reported spend at failure: USD {observed}{excess}; late charges may be missing",
                            file=sys.stderr,
                        )
                    except Exception:
                        print("Reported spend at failure: unavailable", file=sys.stderr)
                raise
        print(f"Run spend: USD {total}")
        return 0
    except Failed as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
    except (
        OSError,
        subprocess.SubprocessError,
        ValueError,
        AttributeError,
        KeyError,
        TypeError,
        InvalidOperation,
    ) as exc:
        print(f"FAIL: {type(exc).__name__}; command and data withheld", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
