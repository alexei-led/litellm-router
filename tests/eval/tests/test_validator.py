import json
import shutil

import pytest
from test_tasks import TASKS, validate_task
from validate import MAX_BYTES, InvalidTask


@pytest.fixture
def task(tmp_path):
    source = TASKS[0]
    target = tmp_path / source.name
    return shutil.copytree(source, target)


@pytest.mark.parametrize(
    ("changes", "error"),
    [
        ({"unexpected": True}, "unknown keys"),
        ({"turns": True}, "expected integer"),
        ({"turns": 2}, "number of followups"),
        ({"id": "999-not-this-one"}, "does not match directory"),
    ],
)
def test_rejects_invalid_metadata(task, changes, error):
    path = task / "task.json"
    path.write_text(json.dumps(json.loads(path.read_text()) | changes))
    with pytest.raises(InvalidTask, match=error):
        validate_task(task)


@pytest.mark.parametrize(
    ("path", "content", "error"),
    [
        ("prompt.md", b"Run check/check.sh", "private path"),
        ("repo/oversized", b"x" * MAX_BYTES, "maximum"),
        ("repo/revealed.py", None, "leaks a private check file"),
        ("check/check.sh", b"exit 0\n", "starter check did not fail"),
    ],
)
def test_rejects_invalid_tasks(task, path, content, error):
    if content is None:
        content = (task / "check/check.py").read_bytes()
    (task / path).write_bytes(content)
    with pytest.raises(InvalidTask, match=error):
        validate_task(task)
