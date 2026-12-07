# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest


SELECT = Path(__file__).resolve().parents[2] / "tools/release/select-bundle-tag.sh"


class SelectBundleTagTest(unittest.TestCase):
    def setUp(self):
        fixture = TemporaryDirectory()
        self.addCleanup(fixture.cleanup)
        self.root = Path(fixture.name)
        commands = self.root / "bin"
        commands.mkdir()
        gh = commands / "gh"
        gh.write_text("#!/bin/sh\nprintf '%s\\n' v1.0.0\n")
        gh.chmod(0o755)
        self.env = {
            **os.environ,
            "PATH": f"{commands}{os.pathsep}{os.environ['PATH']}",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_NOSYSTEM": "1",
            "GUEST_BUNDLE_RELEASE_TAG": "",
            "REFRESH_GUEST_BUNDLE": "",
        }
        self.git("init", "-q")
        self.git("config", "user.name", "Fixture")
        self.git("config", "user.email", "fixture@example.invalid")
        (self.root / "rust/guest-agent").mkdir(parents=True)
        (self.root / "rust/guest-agent/source.rs").write_text("old agent")
        self.write_release_version("1.0.0")
        self.tag("v1.0.0")

    def git(self, *args):
        subprocess.run(["git", *args], cwd=self.root, env=self.env, check=True)

    def write_release_version(self, version, dependency_version="1.0.0"):
        (self.root / "rust/Cargo.toml").write_text(
            f'[workspace.package]\nversion = "{version}"\n\n[profile.release]\nstrip = true\n'
        )
        (self.root / "rust/Cargo.lock").write_text(
            f'[[package]]\nname = "assistant-sandbox-guest-agent"\nversion = "{version}"\n'
            f'\n[[package]]\nname = "registry-dependency"\nversion = "{dependency_version}"\n'
        )

    def tag(self, name):
        self.git("add", "rust")
        self.git("commit", "-qm", name)
        self.git("tag", name)

    def select(self, tag, **overrides):
        return subprocess.check_output(
            ["sh", str(SELECT), "example/repo", tag],
            cwd=self.root,
            env=self.env | overrides,
            text=True,
        ).strip()

    def test_reuses_bundle_for_a_cli_version_change(self):
        self.write_release_version("1.0.1")
        self.tag("v1.0.1")
        self.assertEqual(self.select("v1.0.1"), "v1.0.0")
        self.assertEqual(self.select("v1.0.1", REFRESH_GUEST_BUNDLE="true"), "")

    def test_reuses_bundle_when_only_the_packaged_agent_changes(self):
        (self.root / "rust/guest-agent/source.rs").write_text("updated agent")
        self.tag("v1.0.1")
        self.assertEqual(self.select("v1.0.1"), "v1.0.0")
        self.assertEqual(self.select("v1.0.1", GUEST_BUNDLE_RELEASE_TAG="v1.0.0"), "v1.0.0")

    def test_rebuilds_when_a_registry_dependency_changes(self):
        self.write_release_version("1.0.1", dependency_version="1.0.1")
        self.tag("v1.0.1")
        self.assertEqual(self.select("v1.0.1"), "")
