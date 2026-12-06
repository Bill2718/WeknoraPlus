import pathlib
import subprocess
import sys
import tempfile
import unittest


SCRIPT = pathlib.Path(__file__).resolve().parents[2] / "scripts" / "assemble.py"


def run(*args, cwd=None):
    return subprocess.run(args, cwd=cwd, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)


class AssemblyTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = pathlib.Path(self.tmp.name)
        self.upstream = self.base / "upstream"
        self.upstream.mkdir()
        self.git("init", "-q")
        self.git("config", "user.email", "fixture@example.invalid")
        self.git("config", "user.name", "Fixture")
        (self.upstream / "internal").mkdir()
        (self.upstream / "frontend/src").mkdir(parents=True)
        (self.upstream / "go.mod").write_text("module example.invalid/upstream\n")
        (self.upstream / "native.txt").write_text("original\n")
        self.git("add", ".")
        self.git("commit", "-qm", "fixture")
        self.sha = self.git("rev-parse", "HEAD").stdout.strip()
        self.lock = self.base / "upstream.lock"
        self.lock.write_text(f"repository=https://example.invalid/upstream.git\ncommit={self.sha}\n")
        self.extension = self.base / "extension"
        for part in ("backend", "frontend", "migrations", "native-adapter"):
            (self.extension / part).mkdir(parents=True)
            (self.extension / part / f"{part}.txt").write_text(part)
        (self.extension / "backend/go.mod").write_text("module example.invalid/standalone\n")
        (self.extension / "backend/go.sum").write_text("standalone checksums\n")
        self.patches = self.base / "patches"
        self.patches.mkdir()
        (self.upstream / "native.txt").write_text("patched\n")
        patch = self.git("diff", "--", "native.txt").stdout
        (self.patches / "001-test.patch").write_text(patch)
        self.git("checkout", "--", "native.txt")
        self.output = self.base / "output"

    def git(self, *args):
        result = run("git", *args, cwd=self.upstream)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result

    def assemble(self):
        return run(sys.executable, str(SCRIPT), "--upstream", str(self.upstream),
                   "--lock", str(self.lock), "--extension", str(self.extension),
                   "--patches", str(self.patches), "--output", str(self.output))

    def test_assembles_locked_source_extension_and_patch_without_changing_upstream(self):
        result = self.assemble()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.output / "native.txt").read_text(), "patched\n")
        self.assertEqual((self.output / "internal/documentacl/backend.txt").read_text(), "backend")
        self.assertEqual((self.output / "internal/documentacl/native/native-adapter.txt").read_text(), "native-adapter")
        self.assertEqual((self.output / "frontend/src/extensions/document-acl/frontend.txt").read_text(), "frontend")
        self.assertEqual((self.output / "extensions/document-acl/migrations/migrations.txt").read_text(), "migrations")
        self.assertFalse((self.output / "internal/documentacl/go.mod").exists())
        self.assertFalse((self.output / "internal/documentacl/go.sum").exists())
        self.assertFalse((self.output / ".git").exists())
        self.assertEqual((self.upstream / "native.txt").read_text(), "original\n")
        self.assertEqual(self.git("status", "--porcelain").stdout, "")

    def test_rejects_wrong_commit_without_output(self):
        self.lock.write_text("commit=" + "0" * 40 + "\n")
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(self.output.exists())
        self.assertIn("commit", result.stderr.lower())

    def test_rejects_dirty_upstream_without_output(self):
        (self.upstream / "native.txt").write_text("unsaved\n")
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(self.output.exists())
        self.assertIn("clean", result.stderr.lower())

    def test_rejects_missing_patch_set(self):
        (self.patches / "001-test.patch").unlink()
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("patch", result.stderr.lower())
        self.assertFalse(self.output.exists())

    def test_rejects_bad_patch_without_output(self):
        (self.patches / "001-test.patch").write_text("not a patch\n")
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(self.output.exists())
        self.assertIn("patch", result.stderr.lower())

    def test_preserves_existing_destination(self):
        self.output.mkdir()
        (self.output / "keep").write_text("user data")
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("exists", result.stderr.lower())
        self.assertEqual((self.output / "keep").read_text(), "user data")

    def test_output_inside_another_git_checkout(self):
        other = self.base / "other"
        other.mkdir()
        self.assertEqual(run("git", "init", "-q", cwd=other).returncode, 0)
        self.output = other / "assembled"
        result = self.assemble()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.output / "native.txt").read_text(), "patched\n")

    def test_rejects_subdirectory_as_upstream(self):
        self.upstream = self.upstream / "internal"
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("root", result.stderr.lower())
        self.assertFalse(self.output.exists())

    def test_rejects_output_inside_upstream(self):
        self.output = self.upstream / "generated"
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("upstream", result.stderr.lower())
        self.assertFalse(self.output.exists())

    def test_rejects_existing_extension_destination(self):
        conflict = self.upstream / "internal/documentacl"
        conflict.mkdir()
        (conflict / "keep.txt").write_text("upstream content")
        self.git("add", ".")
        self.git("commit", "-qm", "conflict fixture")
        self.lock.write_text("commit=" + self.git("rev-parse", "HEAD").stdout.strip() + "\n")
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("destination", result.stderr.lower())
        self.assertFalse(self.output.exists())
        self.assertEqual((conflict / "keep.txt").read_text(), "upstream content")

    def test_rejects_symlinked_extension_files(self):
        (self.extension / "backend" / "link").symlink_to(self.base / "outside")
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("symlink", result.stderr.lower())
        self.assertFalse(self.output.exists())

    def test_rejects_nested_backend_modules(self):
        nested = self.extension / "backend/nested"
        nested.mkdir()
        (nested / "go.mod").write_text("module example.invalid/nested\n")
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("nested", result.stderr.lower())
        self.assertFalse(self.output.exists())

    def test_rejects_upstream_symlink_that_escapes_staging(self):
        outside = self.base / "outside"
        outside.mkdir()
        (self.upstream / "frontend/src/extensions").symlink_to(outside, target_is_directory=True)
        self.git("add", ".")
        self.git("commit", "-qm", "symlink fixture")
        self.lock.write_text("commit=" + self.git("rev-parse", "HEAD").stdout.strip() + "\n")
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((outside / "document-acl").exists())
        self.assertFalse(self.output.exists())

    def test_later_patch_failure_does_not_publish_partial_output(self):
        (self.patches / "002-bad.patch").write_text("not a patch\n")
        result = self.assemble()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("002-bad.patch", result.stderr)
        self.assertFalse(self.output.exists())


if __name__ == "__main__":
    unittest.main()
