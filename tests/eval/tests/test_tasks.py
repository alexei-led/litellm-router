import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from validate import MIN_TASKS, task_dirs, validate_task

TASKS = task_dirs()


def test_task_set_size():
    assert len(TASKS) >= MIN_TASKS


@pytest.mark.parametrize("task", TASKS, ids=lambda task: task.name)
def test_task(task):
    validate_task(task)
