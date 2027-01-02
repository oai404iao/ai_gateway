#!/usr/bin/env python3
"""Exercise notice generation without requiring Go or pnpm on CI gate runners."""

import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


SPEC = importlib.util.spec_from_file_location(
    "notices", Path(__file__).with_name("generate-third-party-notices.py")
)
NOTICES = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(NOTICES)


class NoticeTests(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.output = self.root / "out"
        self.source = self.root / "module"
        self.source.mkdir()
        (self.root / "LICENSE").write_text("Go runtime")
        self.info = {
            "GoVersion": "go1.27.3",
            "Path": "github.com/oai404iao/ai_gateway/cmd/gateway",
            "Deps": [{"Path": "example.org/library", "Version": "v1.0.0", "Sum": "h1:abc"}],
        }

    def generate(self):
        responses = [
            json.dumps(self.info),
            f"example.org/library|v1.0.0|h1:abc|{self.source}",
            str(self.root),
            self.info["GoVersion"],
        ]
        with patch.object(NOTICES, "run", side_effect=responses):
            packages = NOTICES.go_packages(self.root / "ai-gateway", self.output)
        NOTICES.write_index(self.output, packages, [])

    def test_runtime_and_nested_module_materials(self):
        (self.source / "LICENSE").write_text("library")
        (self.source / "internal").mkdir()
        (self.source / "internal/NOTICE.txt").write_text("nested notice")
        self.generate()
        files = self.output / "LICENSES/go"
        self.assertEqual((files / "Go_go1.27.3/LICENSE").read_text(), "Go runtime")
        self.assertEqual((files / "example.org_library_v1.0.0/internal/NOTICE.txt").read_text(), "nested notice")
        index = (self.output / "THIRD_PARTY_NOTICES.md").read_text()
        self.assertIn("example.org/library@v1.0.0", index)
        self.assertNotIn(str(self.root), index)

    def test_missing_go_materials_fail_closed(self):
        (self.source / "go.mod").write_text("module example.org/library")
        with self.assertRaisesRegex(RuntimeError, "without a top-level license"):
            self.generate()

    def test_shadcn_source_attribution(self):
        (self.source / "LICENSE").write_text("library")
        self.generate()
        path = "LICENSES/shadcn-ui-MIT.txt"
        index = (self.output / "THIRD_PARTY_NOTICES.md").read_text()
        self.assertIn("shadcn/ui", index)
        self.assertIn(path, index)
        notice = (self.output / path).read_bytes()
        self.assertIn(b"Copyright (c) 2023 shadcn", notice)
        self.assertEqual(notice, (NOTICES.ROOT / path).read_bytes())

    def test_mismatched_binary_is_rejected(self):
        for field, value in (("Version", "v1.1.0"), ("Sum", "h1:other"), ("Replace", {"Path": "../local"})):
            with self.subTest(field=field), patch.dict(self.info["Deps"][0], {field: value}):
                with self.assertRaises(RuntimeError):
                    self.generate()

    def test_frozen_console_tree_keeps_manifest_fallback(self):
        (self.source / "package.json").write_text('{"license":"MIT"}')
        dep = {"from": "example", "version": "1", "path": str(self.source)}
        listing = [{"dependencies": {"example": dep}}]
        (self.root / "production-dependencies.json").write_text(json.dumps(listing))
        with patch.object(NOTICES, "run", side_effect=AssertionError):
            packages = NOTICES.npm_packages(self.root, self.output)
        NOTICES.write_index(self.output, [], packages)
        manifest = "LICENSES/npm/example_1/UPSTREAM_package.json"
        self.assertIn(manifest, (self.output / "THIRD_PARTY_NOTICES.md").read_text())
        self.assertEqual((self.output / manifest).read_bytes(), (self.source / "package.json").read_bytes())


if __name__ == "__main__":
    unittest.main()
