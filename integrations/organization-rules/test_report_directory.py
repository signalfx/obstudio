import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest


ROOT = Path(__file__).resolve().parent
HELPER = ROOT / "report_directory.py"


class ReportDirectoryTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.project = self.root / "project"
        self.project.mkdir()
        self.git("init", "-q")
        (self.project / "app.txt").write_text("application source")
        self.commit()

    def git(self, *arguments):
        return subprocess.run(["git", "-C", str(self.project), *arguments], capture_output=True, text=True, check=True)

    def commit(self):
        self.git("add", ".")
        self.git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "Source")

    def run_helper(self, action, directory="reports", source=None, env=None):
        arguments = [sys.executable, str(HELPER), action, "--project", str(self.project), "--directory", directory]
        if source is not None:
            arguments += ["--source", str(source)]
        return subprocess.run(arguments, env={**os.environ, **(env or {})}, capture_output=True, text=True, timeout=10)

    def test_tracked_files_in_index_and_head_are_preserved(self):
        path = self.project / "reports/source.txt"
        path.parent.mkdir()
        path.write_text("keep tracked source")
        self.commit()
        for state in ("committed", "removed-from-index", "staged-new-file"):
            with self.subTest(state=state):
                if state == "removed-from-index":
                    self.git("rm", "--cached", str(path))
                elif state == "staged-new-file":
                    self.git("reset", "--hard", "HEAD")
                    path = self.project / "new-reports/staged.txt"
                    path.parent.mkdir()
                    path.write_text("keep tracked source")
                    self.git("add", str(path))
                result = self.run_helper("clear", path.parent.name)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("tracked", result.stderr)
                self.assertEqual(path.read_text(), "keep tracked source")

    def test_tracked_file_ancestors_and_case_aliases_are_preserved(self):
        path = self.project / "Reports"
        path.write_text("source file")
        self.commit()
        for directory in ("Reports", "Reports/child", "reports"):
            with self.subTest(directory=directory):
                self.assertNotEqual(self.run_helper("clear", directory).returncode, 0)
                self.assertEqual(path.read_text(), "source file")

    def test_worktree_metadata_is_inspected_at_its_configured_root(self):
        linked = self.root / "linked"
        self.git("worktree", "add", "--detach", str(linked))
        self.project = linked
        (linked / "reports").mkdir()
        path = linked / "reports/source.txt"
        path.write_text("worktree source")
        self.git("add", str(path))
        self.assertNotEqual(self.run_helper("clear").returncode, 0)
        self.assertEqual(path.read_text(), "worktree source")

    def test_nested_repositories_are_preserved_with_and_without_a_parent_repository(self):
        for has_parent in (True, False):
            with self.subTest(parent=has_parent):
                if not has_parent:
                    self.project = self.root / "unversioned"
                    self.project.mkdir()
                nested = self.project / "reports/nested"
                nested.mkdir(parents=True)
                subprocess.run(["git", "init", "-q", str(nested)], check=True, capture_output=True)
                path = nested / "tracked.txt"
                path.write_text("nested source")
                subprocess.run(["git", "-C", str(nested), "add", "."], check=True, capture_output=True)
                self.assertNotEqual(self.run_helper("clear").returncode, 0)
                self.assertEqual(path.read_text(), "nested source")
                self.assertTrue((nested / ".git").is_dir())

    def test_symbolic_links_cannot_redirect_cleanup(self):
        outside = self.root / "outside"
        outside.mkdir()
        sentinel = outside / "keep.txt"
        sentinel.write_text("outside source")
        parent = self.project / "alias"
        parent.symlink_to(outside, target_is_directory=True)
        self.assertNotEqual(self.run_helper("clear", "alias/reports").returncode, 0)
        self.assertTrue(parent.is_symlink())
        target = self.project / "reports"
        target.symlink_to(outside, target_is_directory=True)
        self.assertEqual(self.run_helper("prepare").returncode, 0)
        self.assertFalse(target.is_symlink())
        self.assertEqual(list(target.iterdir()), [])
        self.assertEqual(sentinel.read_text(), "outside source")

    def test_report_paths_inside_nested_checkouts_preserve_tracked_files(self):
        donor = self.project
        for parent_repo in (False, True):
            for worktree in (False, True):
                with self.subTest(parent_repo=parent_repo, worktree=worktree):
                    self.project = self.root / ("job-" + str(parent_repo) + str(worktree))
                    self.project.mkdir()
                    if parent_repo:
                        subprocess.run(["git", "init", "-q", str(self.project)], check=True, capture_output=True)
                    nested = self.project / "nested"
                    if worktree:
                        subprocess.run(["git", "-C", str(donor), "worktree", "add", "--detach", str(nested)], check=True, capture_output=True)
                    else:
                        subprocess.run(["git", "init", "-q", str(nested)], check=True, capture_output=True)
                    tracked = nested / "reports/source.txt"
                    tracked.parent.mkdir()
                    tracked.write_text("nested tracked source")
                    subprocess.run(["git", "-C", str(nested), "add", "."], check=True, capture_output=True)
                    result = self.run_helper("clear", "nested/reports")
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(tracked.read_text(), "nested tracked source")

    def test_bare_repositories_in_unversioned_job_directories_are_preserved(self):
        self.project = self.root / "unversioned"
        self.project.mkdir()
        nested = self.project / "reports/mirror.git"
        subprocess.run(["git", "init", "--bare", "-q", str(nested)], check=True, capture_output=True)
        head = (nested / "HEAD").read_text()
        result = self.run_helper("clear")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((nested / "HEAD").read_text(), head)

    def test_literal_paths_and_custom_directories_publish_only_new_results(self):
        source = self.root / "new-results"
        source.mkdir()
        (source / "result.json").write_text('{"status":"FAIL"}')
        for directory in ("reports[1]", "build/test results"):
            with self.subTest(directory=directory):
                target = self.project / directory
                target.mkdir(parents=True)
                (target / "old-pass.json").write_text('{"status":"PASS"}')
                neighbor = self.project / (directory + "-other")
                neighbor.mkdir(parents=True)
                (neighbor / "keep.txt").write_text("untracked neighbor")
                result = self.run_helper("publish", directory, source)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual([p.name for p in target.iterdir()], ["result.json"])
                self.assertEqual(json.loads((target / "result.json").read_text())["status"], "FAIL")
                self.assertEqual((neighbor / "keep.txt").read_text(), "untracked neighbor")

    def test_newly_tracked_output_is_preserved_at_publication_and_cleanup(self):
        self.assertEqual(self.run_helper("prepare").returncode, 0)
        path = self.project / "reports/added.txt"
        path.write_text("added after setup")
        self.git("add", str(path))
        source = self.root / "results"
        source.mkdir()
        (source / "result.json").write_text("new result")
        for action in ("publish", "clear"):
            with self.subTest(action=action):
                self.assertNotEqual(self.run_helper(action, source=source if action == "publish" else None).returncode, 0)
                self.assertEqual(path.read_text(), "added after setup")

    def test_invalid_paths_and_unreadable_git_state_do_not_remove_files(self):
        path = self.project / "reports/keep.txt"
        path.parent.mkdir()
        path.write_text("keep")
        for directory in ("", ".", "../project/reports", "/tmp/reports", ".git", "nested/../reports", "C:/reports"):
            with self.subTest(directory=directory):
                self.assertNotEqual(self.run_helper("clear", directory).returncode, 0)
                self.assertEqual(path.read_text(), "keep")
        for variable in ("GIT_INDEX_FILE", "GIT_DIR", "GIT_WORK_TREE", "GIT_NAMESPACE"):
            self.assertNotEqual(self.run_helper("clear", env={variable: str(self.root / "other")}).returncode, 0)
            self.assertEqual(path.read_text(), "keep")
        (self.project / ".git/index").write_text("invalid index")
        self.assertNotEqual(self.run_helper("clear").returncode, 0)
        self.assertEqual(path.read_text(), "keep")

    def test_invalid_publication_inputs_leave_previous_files_untouched(self):
        target = self.project / "reports"
        target.mkdir()
        (target / "keep.txt").write_text("previous report")
        self.assertNotEqual(self.run_helper("publish", source=target).returncode, 0)
        source = self.root / "results"
        source.mkdir()
        (source / "linked.txt").symlink_to(target / "keep.txt")
        self.assertNotEqual(self.run_helper("publish", source=source).returncode, 0)
        self.assertEqual((target / "keep.txt").read_text(), "previous report")

    def test_protected_gitlab_entrypoints_reject_tracked_output_before_other_actions(self):
        path = self.project / "reports/source.txt"
        path.parent.mkdir()
        path.write_text("protected source")
        self.commit()
        installation = self.root / "installation"
        installation.mkdir()
        shutil.copyfile(HELPER, installation / HELPER.name)
        verifier = (ROOT / "gitlab-verifier.yml").read_text()
        verifier = textwrap.dedent(re.search(r"(?ms)^  script:\n    - \|\n(.*?)(?=^  artifacts:)", verifier).group(1))
        project = (ROOT / "gitlab-project.sh").read_text()
        for name, script in (("project", project), ("verifier", verifier)):
            with self.subTest(entrypoint=name):
                result = subprocess.run(["bash", "-c", script], env={
                    **os.environ, "CI_PROJECT_DIR": str(self.project), "OBSTUDIO_CI_ROOT": str(installation),
                    "ORG_RULES_REPORT_DIRECTORY": "reports",
                }, capture_output=True, text=True, timeout=10)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("tracked", result.stderr)
                self.assertEqual(path.read_text(), "protected source")
                self.git("diff", "--exit-code", "HEAD", "--")


if __name__ == "__main__":
    unittest.main()
