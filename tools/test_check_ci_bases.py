#!/usr/bin/env python3
"""Exercise CI base handling in isolated repositories without downloading tools."""

import os
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ZERO = "0" * 40


class CheckCIBasesTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.repo = Path(self.temp.name) / "repo"
        self.repo.mkdir()
        self.env = os.environ.copy()
        for name in subprocess.check_output(
            ["git", "rev-parse", "--local-env-vars"], text=True
        ).splitlines():
            self.env.pop(name, None)
        self.env.update(
            GIT_CONFIG_NOSYSTEM="1",
            GIT_CONFIG_GLOBAL=os.devnull,
            GIT_AUTHOR_NAME="Test",
            GIT_AUTHOR_EMAIL="test@example.invalid",
            GIT_COMMITTER_NAME="Test",
            GIT_COMMITTER_EMAIL="test@example.invalid",
        )
        self.git("init", "-q", "--template=")
        (self.repo / "fixture.txt").write_text("first\n")
        self.git("add", "fixture.txt")
        self.git("commit", "-qm", "first")
        self.first = self.git("rev-parse", "HEAD").stdout.strip()
        (self.repo / "fixture.txt").write_text("first\nsecond\n")
        self.git("commit", "-qam", "second")
        self.head = self.git("rev-parse", "HEAD").stdout.strip()

    def git(self, *args):
        return subprocess.run(
            ["git", *args],
            cwd=self.repo,
            env=self.env,
            text=True,
            capture_output=True,
            check=True,
        )

    def run_script(self, script, *args, env=None):
        return subprocess.run(
            ["bash", str(ROOT / "tools" / script), *args],
            cwd=self.repo,
            env=env or self.env,
            text=True,
            capture_output=True,
        )

    def test_repo_zero_and_normal_base_check_committed_whitespace(self):
        for base in (ZERO, self.first):
            env = self.env | {"CHECK_BASE": base}
            self.assertEqual(self.run_script("check-repo.sh", env=env).returncode, 0)
            (self.repo / "fixture.txt").write_text("first\nsecond \n")
            self.git("commit", "-qam", "whitespace")
            result = self.run_script("check-repo.sh", env=env)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("trailing whitespace", result.stdout)
            self.git("reset", "--hard", self.head)

    def scanner_environment(self):
        bin_dir = Path(self.temp.name) / "bin"
        bin_dir.mkdir()
        scanner = Path(self.temp.name) / "scanner"
        scanner.write_text(
            "#!/bin/bash\n"
            'printf "%s\\n" "$@" >"$SCAN_ARGS"\n'
            'for arg in "$@"; do\n'
            '  case "$arg" in --log-opts=*) git rev-list "${arg#--log-opts=}" >"$SCAN_COMMITS" ;; esac\n'
            "done\n"
        )
        scanner.chmod(0o755)
        commands = {
            "curl": '#!/bin/bash\nwhile [[ $1 != -o ]]; do shift; done\n: >"$2"\n',
            "sha256sum": "#!/bin/bash\nexit 0\n",
            "tar": '#!/bin/bash\nwhile [[ $1 != -C ]]; do shift; done\ncp "$FAKE_SCANNER" "$2/gitleaks"\n',
            "bash": '#!/bin/bash\nif [[ $1 == tools/precommit/test-gitleaks.sh ]]; then exit 0; fi\nexec /bin/bash "$@"\n',
        }
        for name, content in commands.items():
            path = bin_dir / name
            path.write_text(content)
            path.chmod(0o755)
        return self.env | {
            "PATH": f"{bin_dir}:{self.env['PATH']}",
            "FAKE_SCANNER": str(scanner),
            "SCAN_ARGS": str(Path(self.temp.name) / "args"),
            "SCAN_COMMITS": str(Path(self.temp.name) / "commits"),
        }

    def test_secret_scan_ranges_and_invalid_bases(self):
        env = self.scanner_environment()
        for base, expected in (
            (ZERO, {self.first, self.head}),
            (self.first, {self.head}),
        ):
            result = self.run_script(
                "check-secrets.sh", base, self.head, "push", env=env
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(
                set(Path(env["SCAN_COMMITS"]).read_text().splitlines()), expected
            )
            self.assertIn("--redact", Path(env["SCAN_ARGS"]).read_text().splitlines())
        for base, head in (("1" * 40, self.head), (ZERO, "2" * 40)):
            result = self.run_script("check-secrets.sh", base, head, "push", env=env)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("unavailable", result.stderr)


if __name__ == "__main__":
    unittest.main()
