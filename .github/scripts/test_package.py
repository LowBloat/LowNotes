import plistlib
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "packaging"))

import package  # noqa: E402


class PackageTests(unittest.TestCase):
    def config(self, kind):
        config = package.nfpm_config(kind, Path("lownotes"), Path("lownotes-mcp"), Path("LowNotes.desktop"))
        return config, {entry["dst"]: entry for entry in config["contents"]}

    def test_takes_the_place_of_v05(self):
        # dpkg and rpm replace a package only by its name. The file names keep the
        # pinned icons, and the bridge of the AI apps where they were.
        for kind in ("deb", "rpm"):
            config, files = self.config(kind)
            self.assertEqual(config["name"], "low-notes")
            self.assertIn("/usr/share/applications/LowNotes.desktop", files)
            self.assertEqual(files["/usr/bin/lownotes"]["file_info"]["mode"], 0o755)
            self.assertEqual(files["/usr/bin/lownotes-mcp"]["file_info"]["mode"], 0o755)
        config, files = self.config("archlinux")
        self.assertEqual(config["name"], "lownotes-bin")
        self.assertIn("/usr/share/applications/lownotes.desktop", files)

    def test_needs_nothing_that_v05_did_not_need(self):
        # Its updater runs dpkg -i or rpm -U, which do not bring new dependencies.
        self.assertEqual(self.config("deb")[0]["depends"], ["libwebkit2gtk-4.1-0", "libgtk-3-0"])
        self.assertEqual(
            self.config("rpm")[0]["depends"],
            ["libwebkit2gtk-4.1.so.0()(64bit)", "libgtk-3.so.0()(64bit)"],
        )

    def test_archive_keeps_the_permission_to_run(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "a.tar.gz"
            package.archive(output, [("A.app/Contents/MacOS/a", b"program", True), ("A.app/Contents/Info.plist", b"", False)])
            with tarfile.open(output) as tar:
                modes = {entry.name: (entry.isdir(), entry.mode) for entry in tar}
        # The updater of v0.5 leaves out the first folder and makes no other by itself.
        self.assertEqual(list(modes)[0], "A.app")
        self.assertEqual(modes["A.app/Contents/MacOS"], (True, 0o755))
        self.assertEqual(modes["A.app/Contents/MacOS/a"], (False, 0o755))
        self.assertEqual(modes["A.app/Contents/Info.plist"], (False, 0o644))

    def test_the_test_application_is_another_one(self):
        real, test = (plistlib.loads(package.info_plist(flag)) for flag in (False, True))
        self.assertEqual(real["CFBundleIdentifier"], "dev.lowbloat.lownotes")
        self.assertNotEqual(real["CFBundleIdentifier"], test["CFBundleIdentifier"])
        self.assertNotEqual(real["CFBundleName"], test["CFBundleName"])

    def test_desktop_entry_has_the_lines_of_linux(self):
        entry = package.text(ROOT / "packaging/linux/LowNotes.desktop")
        self.assertNotIn(b"\r", entry)
        self.assertIn(b"StartupWMClass=lownotes\n", entry)
        self.assertIn('ProgramName: "lownotes"', (ROOT / "main.go").read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
