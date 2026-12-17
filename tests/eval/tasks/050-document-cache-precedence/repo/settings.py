from pathlib import Path


def cache_home(flag, env):
    return Path(flag or env.get("WORK_CACHE_HOME") or ".work-cache")
