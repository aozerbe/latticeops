import os
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import blackarch_repair as br


class ParseShebangTests(unittest.TestCase):
    def test_strips_whitespace_after_hashbang(self):
        parsed = br.parse_shebang("#!   /usr/bin/python3")
        self.assertEqual(parsed["command"], "/usr/bin/python3")
        self.assertTrue(parsed["valid"])

    def test_env_interpreter(self):
        parsed = br.parse_shebang("#!/usr/bin/env python3")
        self.assertEqual(parsed["kind"], "env")
        self.assertEqual(parsed["command"], "python3")
        self.assertTrue(parsed["valid"])

    def test_missing_env_interpreter(self):
        parsed = br.parse_shebang("#!/usr/bin/env definitely-not-a-real-interpreter-xyz")
        self.assertEqual(parsed["kind"], "env")
        self.assertEqual(parsed["command"], "definitely-not-a-real-interpreter-xyz")
        self.assertFalse(parsed["valid"])

    def test_non_shebang(self):
        self.assertIsNone(br.parse_shebang("echo hello"))


class PipCheckParsingTests(unittest.TestCase):
    def test_missing_and_conflicts_and_backports(self):
        parsed = br.parse_pip_check(
            "bloodhound 1.9.0 requires ldap3-ad-auth, which is not installed.\n"
            "pwntools 4.15.1 requires unix-ar, which is not installed.\n"
            "example 1.0 requires argparse, which is not installed.\n"
            "mitmproxy 8.0.0 has requirement cryptography<38, but you have cryptography 46.0.3.\n"
        )
        self.assertEqual(parsed["missing_count"], 3)
        self.assertEqual(parsed["real_missing_count"], 2)
        self.assertEqual(parsed["conflict_count"], 1)
        self.assertEqual(parsed["stdlib_backport_false_positives"], ["argparse"])


class PacmanLogParsingTests(unittest.TestCase):
    def test_selects_largest_close_removal_cluster(self):
        with tempfile.TemporaryDirectory() as tmp:
            log = Path(tmp) / "pacman.log"
            log.write_text(
                "[2026-12-01T00:00:00+0000] [ALPM] removed old-one (1-1)\n"
                "[2026-12-10T05:50:00+0000] [ALPM] removed a (1-1)\n"
                "[2026-12-10T05:50:04+0000] [ALPM] removed b (2-1)\n"
                "[2026-12-10T05:50:08+0000] [ALPM] removed c (3-1)\n",
                encoding="utf-8",
            )
            parsed = br.parse_pacman_log_removals(log)
        self.assertEqual(parsed["events_count"], 4)
        self.assertEqual(parsed["cluster_count"], 3)
        self.assertEqual([row["package"] for row in parsed["cluster"]], ["a", "b", "c"])


class FilesSectionTests(unittest.TestCase):
    def test_parse_files_section(self):
        files = br._parse_files_section("%FILES%\nusr/bin/foo\nusr/share/foo/\n\n%BACKUP%\n")
        self.assertEqual(files, ["/usr/bin/foo"])


class RestoreSelectionTests(unittest.TestCase):
    def test_leaf_selection_prefers_blackarch_tools_not_libraries(self):
        rows = [
            {"package": "eyewitness", "available": True, "groups": ["blackarch", "blackarch-webapp"]},
            {"package": "python-greenery", "available": True, "groups": []},
            {"package": "haskell-pandoc-server", "available": True, "groups": []},
            {"package": "unknown-tool", "available": True, "groups": ["blackarch-scanner"]},
            {"package": "gone", "available": False, "groups": ["blackarch"]},
        ]
        self.assertEqual(br.select_leaf_restore_candidates(rows), ["eyewitness", "unknown-tool"])


class CompatCopyTests(unittest.TestCase):
    def test_copy_soname_closure_copies_target_and_link(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "extract"
            lib = root / "usr" / "lib"
            lib.mkdir(parents=True)
            target = lib / "libexample.so.1.0.0"
            target.write_bytes(b"example")
            os.symlink("libexample.so.1.0.0", lib / "libexample.so.1")
            dest = Path(tmp) / "dest"
            dest.mkdir()
            copied = br.copy_soname_closure(root, "libexample.so.1", dest)
            self.assertTrue((dest / "libexample.so.1.0.0").is_file())
            self.assertTrue((dest / "libexample.so.1").is_symlink())
            self.assertEqual(os.readlink(dest / "libexample.so.1"), "libexample.so.1.0.0")
            self.assertEqual(len(copied), 2)


class ElfMachineTests(unittest.TestCase):
    def test_current_python_is_x86_64_elf(self):
        self.assertEqual(br.elf_machine(Path(sys.executable).resolve()), 62)


if __name__ == "__main__":
    unittest.main()
