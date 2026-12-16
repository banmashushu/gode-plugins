import json
from pathlib import Path
import tempfile
import unittest

from plugin_ui import resources, stage


class OfflinePackageTests(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.root = Path(root.name)
        self.spec = {"kind": "webview", "entry": "ui/index.html", "resources": ["ui/site.js"]}
        self.mf = {"permissions": ["ui:webview"], "contributes": {
            "panels": [{"id": "board", "renderers": [self.spec]}]}}
        (self.root / "ui").mkdir()
        for path in ["index.html", "site.js", "local.env"]:
            (self.root / "ui" / path).write_text("local asset")

    def test_include_only_manifest_files(self):
        (self.root / "gode-plugin.json").write_text(json.dumps(self.mf))
        out = self.root / "staged"
        stage(self.root, out)
        self.assertEqual(sorted(p.name for p in (out / "ui").iterdir()), ["index.html", "site.js"])
        self.assertEqual(resources({"contributes": {"sidebarViews": []}}), set())

    def test_reject_unknown_assets_and_links(self):
        for files in [["../secret"], ["ui/a.xml"], ["ui/%72.js"], ["ui/site.js", "ui/site.js"]]:
            self.spec["resources"] = files
            with self.assertRaises(ValueError):
                resources(self.mf)
        for name in ("ui/missing.js", "ui/link.js"):
            self.spec["resources"] = [name]
            (self.root / "gode-plugin.json").write_text(json.dumps(self.mf))
            if name.endswith("link.js"):
                (self.root / name).symlink_to(self.root / "ui/site.js")
            with self.assertRaises(ValueError):
                stage(self.root, self.root / "other")


if __name__ == "__main__":
    unittest.main()
