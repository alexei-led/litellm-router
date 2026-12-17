"""Validate the fixed evaluation set without a runner or a model."""

import json
import os
import re
import shutil
import signal
import stat
import subprocess
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent
TASKS = ROOT / "tasks"
MAX_BYTES = 200_000
CHECK_SECONDS = 60
MIN_TASKS = 50
PRIVATE_REF = re.compile(rb"(?:check[/\\]|check\.sh|solution[/\\])", re.IGNORECASE)


class InvalidTask(ValueError):
    """A task cannot be used or does not score its reference correctly."""


def task_dirs() -> list[Path]:
    return sorted(path for path in TASKS.iterdir() if not path.name.startswith("."))


def read_json(path: Path):
    def unique_pairs(pairs):
        data = dict(pairs)
        if len(data) != len(pairs):
            raise InvalidTask(f"{path.name}: duplicate JSON key")
        return data

    return json.loads(path.read_text(encoding="utf-8"), object_pairs_hook=unique_pairs)


def check_schema(value, rule: dict, at: str) -> None:
    # Only the keywords used by task-format.json. Refuse unsupported schema edits.
    supported = {
        "$schema",
        "title",
        "type",
        "required",
        "properties",
        "additionalProperties",
        "enum",
        "pattern",
        "minLength",
        "minimum",
        "minItems",
        "items",
    }
    if unknown := rule.keys() - supported:
        raise InvalidTask(f"{at}: unsupported schema keywords: {sorted(unknown)}")
    types = {"object": dict, "integer": int, "array": list, "string": str}
    kind = rule.get("type")
    if kind and (kind not in types or type(value) is not types[kind]):
        raise InvalidTask(f"{at}: expected {kind}")
    if "enum" in rule and value not in rule["enum"]:
        raise InvalidTask(f"{at}: expected one of {rule['enum']}")
    if isinstance(value, dict):
        if missing := set(rule.get("required", ())) - value.keys():
            raise InvalidTask(f"{at}: missing keys {sorted(missing)}")
        props = rule.get("properties", {})
        if rule.get("additionalProperties") is False and (
            extra := value.keys() - props.keys()
        ):
            raise InvalidTask(f"{at}: unknown keys {sorted(extra)}")
        for key in value.keys() & props.keys():
            check_schema(value[key], props[key], f"{at}.{key}")
    elif isinstance(value, str):
        if len(value) < rule.get("minLength", 0):
            raise InvalidTask(f"{at}: too short")
        if "pattern" in rule and re.fullmatch(rule["pattern"], value) is None:
            raise InvalidTask(f"{at}: does not match {rule['pattern']}")
    elif type(value) is int and "minimum" in rule and value < rule["minimum"]:
        raise InvalidTask(f"{at}: below {rule['minimum']}")
    elif isinstance(value, list):
        if len(value) < rule.get("minItems", 0):
            raise InvalidTask(f"{at}: too few items")
        for i, item in enumerate(value):
            check_schema(item, rule["items"], f"{at}[{i}]")


def task_files(task: Path) -> list[Path]:
    files = []
    size = 0
    for path in task.rglob("*"):
        info = path.lstat()
        if stat.S_ISDIR(info.st_mode):
            continue
        if not stat.S_ISREG(info.st_mode):
            raise InvalidTask(
                f"{path.relative_to(task)}: only regular files are allowed"
            )
        files.append(path)
        size += info.st_size
    if size > MAX_BYTES:
        raise InvalidTask(f"task uses {size} bytes (maximum {MAX_BYTES})")
    return files


def validate_layout(task: Path) -> dict:
    if task.is_symlink() or not task.is_dir():
        raise InvalidTask("expected a task directory")
    files = task_files(task)
    expected = {"task.json", "prompt.md", "repo", "check", "solution"}
    if {item.name for item in task.iterdir()} != expected:
        raise InvalidTask(f"expected exactly {', '.join(sorted(expected))}")
    for name in ("repo", "solution", "check"):
        if not any((task / name) in path.parents for path in files):
            raise InvalidTask(f"{name}/ has no files")
    if task / "check/check.sh" not in files:
        raise InvalidTask("check/check.sh is missing")

    metadata = read_json(task / "task.json")
    check_schema(metadata, read_json(ROOT / "task-format.json"), "task.json")
    if metadata["id"] != task.name:
        raise InvalidTask("task.json id does not match directory")
    followups = metadata.get("followups", [])
    if len(followups) != metadata["turns"] - 1:
        raise InvalidTask("turns must equal one plus the number of followups")

    prompt = task / "prompt.md"
    if not prompt.read_text(encoding="utf-8").strip() or any(
        not msg.strip() for msg in followups
    ):
        raise InvalidTask("empty prompt or follow-up")
    hidden_files = [path for path in files if task / "check" in path.parents]
    hidden_names = {path.name for path in hidden_files}
    hidden_contents = {path.read_bytes() for path in hidden_files}
    for path in files:
        if path == prompt or task / "repo" in path.parents:
            data = path.read_bytes()
            if PRIVATE_REF.search(data):
                raise InvalidTask(f"{path.relative_to(task)} refers to a private path")
            if path.name in hidden_names or data in hidden_contents:
                raise InvalidTask(
                    f"{path.relative_to(task)} leaks a private check file"
                )
    if any(PRIVATE_REF.search(msg.encode()) for msg in followups):
        raise InvalidTask("a follow-up refers to a private path")
    return metadata


def run_check(task: Path, *, solved: bool) -> tuple[int, str]:
    with tempfile.TemporaryDirectory(prefix="eval-task-") as directory:
        workspace = Path(directory) / "workspace"
        shutil.copytree(task / "repo", workspace)
        if solved:
            shutil.copytree(task / "solution", workspace, dirs_exist_ok=True)
        env = os.environ | {
            "UV_OFFLINE": "1",
            "GOTOOLCHAIN": "local",
            "GOPROXY": "off",
            "GOSUMDB": "off",
            "PYTHONDONTWRITEBYTECODE": "1",
            "LC_ALL": "C",
            "TZ": "UTC",
        }
        with subprocess.Popen(
            ["sh", str(task / "check/check.sh"), str(workspace)],
            cwd=workspace,
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        ) as proc:
            try:
                output, _ = proc.communicate(timeout=CHECK_SECONDS)
            except subprocess.TimeoutExpired as exc:
                try:
                    os.killpg(proc.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                proc.communicate()
                raise InvalidTask(
                    f"check exceeded {CHECK_SECONDS}s (solved={solved})"
                ) from exc
            return proc.returncode, output.decode(errors="replace")


def validate_task(task: Path) -> dict:
    metadata = validate_layout(task)
    before, _ = run_check(task, solved=False)
    if before <= 0:
        raise InvalidTask(f"starter check did not fail normally (status {before})")
    after, output = run_check(task, solved=True)
    if after != 0:
        raise InvalidTask(
            f"reference check failed (status {after}):\n{output.rstrip()}"
        )
    return metadata


def main() -> int:
    tasks = task_dirs()
    failures = 0
    if len(tasks) < MIN_TASKS:
        print(f"FAIL: found {len(tasks)} tasks, need at least {MIN_TASKS}")
        failures += 1
    for task in tasks:
        try:
            metadata = validate_task(task)
        except (OSError, ValueError) as exc:
            print(f"{task.name}: FAIL: {exc}", flush=True)
            failures += 1
        else:
            print(
                f"{task.name}: {metadata['activity']} {metadata['expectedTier']}; "
                "fail-before OK; pass-after OK",
                flush=True,
            )
    return int(failures != 0)


if __name__ == "__main__":
    raise SystemExit(main())
