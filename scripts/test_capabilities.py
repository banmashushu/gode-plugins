import json
import unittest
from pathlib import Path

import plugin_ui


class CapabilityContract(unittest.TestCase):
    def test_release_and_local_entry_validation(self):
        runtime = {"kind": "stdio-rpc", "entry": {"any": "bin/helper"}}
        manifest = {"id": "demo.safe", "version": "0.1.1-beta+4", "runtime": runtime}
        self.assertEqual(plugin_ui.build_entry(manifest, "darwin-arm64"), "bin/helper")
        for name in ("../run", "/tmp/run", "bin//name", r"bin\run", "file:command",
                     "gode-plugin.json", ".gode-local-inventory", "gode-plugin.test.json",
                     "ui/page.html", "bin/../../run", "line\nbreak", ""):
            runtime["entry"]["any"] = name
            with self.subTest(name=name), self.assertRaises(ValueError):
                plugin_ui.build_entry(manifest, "darwin-arm64")
        runtime["entry"]["any"] = "bin/helper"
        for key in ("id", "version"):
            with self.assertRaises(ValueError):
                plugin_ui.build_entry(dict(manifest, **{key: "../bad"}), "darwin-arm64")

    def test_shared_compatibility_matrix(self):
        sdk = Path(__file__).resolve().parents[1] / "pkg/godeplugin/testdata"
        fixture = json.loads((sdk / "compatibility.json").read_text())
        for row in fixture["rows"]:
            with self.subTest(name=row["name"]):
                self.assertEqual(plugin_ui.capability_profile(row["manifest"]), row.get("profile"))


if __name__ == "__main__":
    unittest.main()
