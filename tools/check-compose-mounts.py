"""Check checked-in Compose files without a daemon, interpolation or secrets."""

import subprocess
import sys
from pathlib import Path

import yaml

BASE = "deploy/compose/compose.yaml"
R1 = "experiments/perf/r1/compose.yaml"
PERSONAL = "deploy/personal/compose.example.yaml"
CONFIG = "${R1_CONFIG_DIR:?prepare R1 config}"
HOME_CONFIG = "${HOME}/.config/litellm-model-router"
WORK = "deploy/personal/compose.work.example.yaml"
WORK_CONFIG = "${WORK_ROUTER_DIR:?set the private work stack directory}"
# Static files only: a replacement by rename is not visible until recreation.
FILES = {
    (BASE, "./litellm/adapter.json", "/etc/router/adapter.json"),
    (BASE, "../../src/adapter/router_adapter.py", "/adapter/router_adapter.py"),
    (BASE, "./litellm/seed.sql", "/seed.sql"),
    (R1, CONFIG + "/${R1_ARM:?set R1_ARM}.yaml", "/r1-config.yaml"),
    (R1, "./secrets/redis-tls/ca.pem", "/etc/redis/ca.pem"),
    (R1, "./secrets/redis-tls/ca.pem", "/cert.pem"),
    (R1, "./secrets/redis-tls/server.key", "/key.pem"),
    (
        "experiments/perf/r1/compose-profile.yaml",
        "${R1_PROFILE_BINARY:?build the diagnostic sidecar}",
        "/router",
    ),
    (
        "experiments/perf/r1/compose-tail.yaml",
        "${R1_PROFILE_BINARY:?build the attribution sidecar}",
        "/router",
    ),
    (PERSONAL, HOME_CONFIG + "/litellm.personal.yaml", "/live/litellm.personal.yaml"),
    (WORK, WORK_CONFIG + "/litellm.work.yaml", "/live/litellm.work.yaml"),
}
EXTERNAL_DIRS = {
    WORK: {WORK_CONFIG + "/catalogs"},
    R1: {CONFIG + suffix for suffix in ("/catalog", "/timing-1", "/timing-2")},
    PERSONAL: {HOME_CONFIG + "/catalogs", "${HOME}/.valar"},
}


class ComposeLoader(yaml.SafeLoader):
    pass


def compose_tag(loader, node):
    # Inspect a replacement value without merging overlays.
    if isinstance(node, yaml.SequenceNode):
        return loader.construct_sequence(node)
    if isinstance(node, yaml.MappingNode):
        return loader.construct_mapping(node)
    return None


for tag in ("!override", "!reset"):
    ComposeLoader.add_constructor(tag, compose_tag)


def bind_mount(volume):
    if isinstance(volume, dict):
        if volume.get("type") == "bind":
            return volume["source"], volume["target"], volume.get("read_only") is True
        return None
    # A source interpolation can contain a colon; the absolute target follows :/.
    source, separator, suffix = volume.partition(":/")
    if separator and source.startswith((".", "/", "~", "$")):
        target, _, mode = suffix.partition(":")
        return source, "/" + target, "ro" in mode.split(",")
    return None


def check(path):
    base = Path(
        BASE
        if path.startswith(("tests/integration/", "experiments/perf/r1/"))
        else path
    ).parent
    doc = yaml.load(Path(path).read_text(), Loader=ComposeLoader) or {}
    for name, service in (doc.get("services") or {}).items():
        for volume in (service or {}).get("volumes") or ():
            if not (mount := bind_mount(volume)):
                continue
            source, target, read_only = mount
            if read_only and (path, source, target) in FILES:
                continue
            if source in EXTERNAL_DIRS.get(path, ()) or (
                source.startswith(("./", "../"))
                and "$" not in source
                and (base / source).is_dir()
            ):
                continue
            yield f"{path}: {name}: {source} -> {target}: bind a directory, not an unapproved file"


if __name__ == "__main__":
    paths = sys.argv[1:] or subprocess.check_output(
        [
            "git",
            "ls-files",
            "-z",
            "--",
            ":(glob)**/compose*.yaml",
            ":(glob)**/compose*.yml",
        ],
        text=True,
    ).strip("\0").split("\0")
    if errors := [error for path in filter(None, paths) for error in check(path)]:
        sys.exit("\n".join(errors))
