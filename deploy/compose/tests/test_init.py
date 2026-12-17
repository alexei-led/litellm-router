"""Key generation tests, independent of the running stack."""

import os
import re
import shutil
import subprocess
from hashlib import sha256
from pathlib import Path
from stat import S_IMODE

import pytest

SOURCE = Path(__file__).resolve().parents[1] / "scripts" / "init.sh"
ENV = r"LITELLM_MASTER_KEY=sk-local-[0-9a-f]{48}\nPOSTGRES_PASSWORD=[0-9a-f]{48}\n"
HMAC = r"[0-9a-f]{64}\n"


@pytest.fixture
def init(tmp_path):
    scripts = tmp_path / "scripts"
    scripts.mkdir()
    return Path(shutil.copy2(SOURCE, scripts))


def valid(path, pattern):
    return re.fullmatch(pattern, path.read_text()) is not None


def digest(path):
    return sha256(path.read_bytes()).hexdigest()


def test_init_repairs_empty_and_partial_files_and_keeps_valid_keys(init):
    root = init.parent.parent
    env = root / ".env"
    key = root / "secrets" / "router-hmac"
    key.parent.mkdir(mode=0o700)
    env.touch()
    key.write_text("a0b1partial\n")

    subprocess.run([init], check=True)
    assert valid(env, ENV) and valid(key, HMAC)
    assert S_IMODE(env.stat().st_mode) == 0o600
    assert S_IMODE(key.stat().st_mode) == 0o444
    before = (digest(env), digest(key))

    subprocess.run([init], check=True)
    assert (digest(env), digest(key)) == before


@pytest.mark.parametrize("target", [".env", "secrets/router-hmac"])
def test_init_does_not_publish_partial_output_after_generator_failure(init, target):
    root = init.parent.parent
    if target.endswith("router-hmac"):
        subprocess.run([init], check=True)
    original = root / target
    if original.exists():
        original.chmod(0o600)
    original.write_text("incomplete fixture\n")
    before = digest(original)

    # Fail after writing partial output; for .env this is the second generator.
    openssl = root / "openssl"
    openssl.write_text("""#!/bin/sh
if [ "$3" = 24 ] && [ ! -f "$GENERATOR_MARKER" ]; then
  touch "$GENERATOR_MARKER"
  printf '%048d\\n' 1
  exit 0
fi
printf 'unfinished'
exit 5
""")
    openssl.chmod(0o700)
    result = subprocess.run(
        [init],
        check=False,
        env={
            **os.environ,
            "PATH": f"{root}{os.pathsep}{os.environ['PATH']}",
            "GENERATOR_MARKER": str(root / "started"),
        },
    )
    assert result.returncode == 5
    assert (root / "started").is_file() == (target == ".env")
    assert digest(original) == before
    assert list(original.parent.glob(original.name + ".*")) == []


def test_init_renews_invalid_redis_tls_pair(init):
    subprocess.run([init, "--redis-tls"], check=True)
    tls_dir = init.parent.parent / "secrets" / "redis-tls"
    cert, key = tls_dir / "ca.pem", tls_dir / "server.key"
    old_key = digest(key)
    cert.chmod(0o600)
    cert.write_text("invalid certificate\n")

    subprocess.run([init, "--redis-tls"], check=True)
    assert digest(key) != old_key
    assert S_IMODE(cert.stat().st_mode) == S_IMODE(key.stat().st_mode) == 0o444
    subprocess.run(
        ["openssl", "x509", "-checkend", "0", "-noout", "-in", cert], check=True
    )
    assert subprocess.check_output(
        ["openssl", "x509", "-pubkey", "-noout", "-in", cert]
    ) == subprocess.check_output(["openssl", "pkey", "-pubout", "-in", key])
    renewed = (digest(cert), digest(key))
    subprocess.run([init, "--redis-tls"], check=True)
    assert (digest(cert), digest(key)) == renewed
