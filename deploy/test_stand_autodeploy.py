from contextlib import closing
import importlib.util
import io
import json
from pathlib import Path
import sqlite3
import subprocess
import sys
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch


spec = importlib.util.spec_from_file_location(
    "stand_autodeploy", Path(__file__).with_name("stand-autodeploy.py"))
deploy = importlib.util.module_from_spec(spec)
spec.loader.exec_module(deploy)

PREVIOUS = "1" * 40
CANDIDATE = "2" * 40


class DeploymentTest(unittest.TestCase):
    def test_ci_requires_latest_successful_push_for_the_candidate(self):
        push = {"event": "push", "head_branch": "develop", "head_sha": CANDIDATE,
                "run_number": 9, "run_attempt": 1, "status": "completed", "conclusion": "success"}
        unrelated = [{**push, "event": "pull_request", "run_number": 10},
                     {**push, "head_sha": PREVIOUS, "run_number": 11}]
        scenarios = [
            (unrelated, False),
            (unrelated + [push], True),
            (unrelated + [push, {**push, "run_attempt": 2, "status": "in_progress"}], False),
            (unrelated + [push, {**push, "run_number": 12, "conclusion": "failure"}], False),
        ]
        for runs, expected in scenarios:
            with self.subTest(expected=expected, runs=runs):
                with patch.object(deploy, "urlopen", return_value=io.BytesIO(
                        json.dumps({"workflow_runs": runs}).encode())) as fetch:
                    self.assertEqual(deploy.green_ci(CANDIDATE), expected)
                    self.assertIn(f"branch=develop&event=push&head_sha={CANDIDATE}",
                                  fetch.call_args.args[0].full_url)

    def test_documentation_comparison_uses_the_deployed_tree_and_counts_both_rename_paths(self):
        with TemporaryDirectory() as folder:
            root = Path(folder)
            git = ["git", "-C", folder, "-c", "user.name=Test", "-c",
                   "user.email=test@example.invalid", "-c", "commit.gpgsign=false"]

            def commit(message):
                subprocess.run([*git, "add", "-A"], check=True, capture_output=True)
                subprocess.run([*git, "commit", "-m", message], check=True, capture_output=True)
                return subprocess.check_output([*git, "rev-parse", "HEAD"]).decode().strip()

            subprocess.run([*git, "init"], check=True, capture_output=True)
            (root / "ui").mkdir()
            (root / "ui" / "Panel.svelte").write_text("old")
            deployed = commit("deployed")
            (root / "docs").mkdir()
            (root / "docs" / "guide\nwith-space .md").write_text("docs")
            (root / "README.md").write_text("root docs")
            docs = commit("documentation")
            self.assertTrue(deploy.documentation_only(git, deployed, docs))
            (root / "ui" / "Panel.svelte").write_text("new")
            code = commit("code")
            (root / "README.md").write_text("more docs")
            head = commit("more documentation")
            self.assertTrue(deploy.documentation_only(git, code, head))
            self.assertFalse(deploy.documentation_only(git, deployed, head))
            (root / "ui" / "Panel.svelte").rename(root / "docs" / "Panel.md")
            renamed = commit("move component into documentation")
            self.assertFalse(deploy.documentation_only(git, head, renamed))

    def test_docs_skip_records_comparison_without_preparing_or_switching_release(self):
        with TemporaryDirectory() as folder, \
                patch.dict(deploy.os.environ, {"KM_STAND_DIR": "/stand", "XDG_RUNTIME_DIR": "/run/user/7012"}), \
                patch.object(deploy.os, "getuid", return_value=7012), \
                patch.object(deploy, "run", side_effect=[b"unix:///run/user/7012/docker.sock",
                                                        b'["name=rootless"]'] * 2), \
                patch.object(deploy, "Stand"), patch.object(deploy, "current_revision", return_value=PREVIOUS), \
                patch.object(deploy, "develop_head", return_value=CANDIDATE), \
                patch.object(deploy, "green_ci", return_value=True) as ci, \
                patch.object(deploy, "candidate_git"), \
                patch.object(deploy, "documentation_only", return_value=True) as compare, \
                patch.object(deploy, "prepare_release") as prepare, patch.object(deploy, "deploy") as switch:
            state = Path(folder)
            args = SimpleNamespace(check=False, retry=False)
            deploy.run_deploy(state, args)
            deploy.run_deploy(state, args)
            ci.assert_called_once_with(CANDIDATE)
            self.assertEqual(compare.call_args.args[1:], (PREVIOUS, CANDIDATE))
            compare.assert_called_once()
            prepare.assert_not_called()
            switch.assert_not_called()
            self.assertEqual((state / "checked-docs").read_text(), f"{PREVIOUS} {CANDIDATE}\n")
            self.assertFalse((state / "active").exists())

    def test_updates_both_image_lines_without_modifying_other_values(self):
        env = ("KILO_MAN_WEB_PORT=8443\n"
               "KILO_MAN_COORDINATOR_IMAGE=old-coordinator\n"
               "KILO_MAN_EXECUTOR_IMAGE=old-executor\n"
               "DOCKER_GID=989\n")
        images = {"coordinator": "new-coordinator", "executor": "new-executor"}
        self.assertEqual(deploy.image_env(env, images),
                         env.replace("old-coordinator", "new-coordinator")
                         .replace("old-executor", "new-executor"))
        with self.assertRaises(deploy.DeployError):
            deploy.image_env(env + "KILO_MAN_EXECUTOR_IMAGE=other\n", images)

    def test_defers_if_a_call_appears_while_stopping_leader(self):
        old = Mock(directory=Path("/old"))
        new = Mock(directory=Path("/new"))
        with TemporaryDirectory() as folder, patch.object(deploy, "idle", return_value=False):
            state = Path(folder)
            deploy.deploy(state, old, new, PREVIOUS, CANDIDATE, "helper", "127.0.0.1", "CA")
            self.assertEqual([item.args for item in old.compose.call_args_list],
                             [("stop", "leader"), ("start", "leader")])
            new.compose.assert_not_called()
            self.assertFalse((state / "pending.json").exists())

    def test_failed_health_check_restores_database_before_old_leader(self):
        old = Mock(directory=Path("/old"))
        new = Mock(directory=Path("/new"))
        events = []
        old.compose.side_effect = lambda *args: events.append(("old", *args))
        new.compose.side_effect = lambda *args: events.append(("new", *args))

        def database(stand, helper, mode, **kwargs):
            events.append(("database", mode))
            if mode == "restore":
                self.assertEqual(kwargs["stdin"].read(), b"snapshot")
            if mode == "backup":
                kwargs["stdout"].write(b"snapshot")
                kwargs["stdout"].flush()
            if mode == "schema":
                return str(events.count(("database", "schema"))).encode()

        with TemporaryDirectory() as folder, patch.object(deploy, "idle", return_value=True), \
                patch.object(deploy, "database", side_effect=database), \
                patch.object(deploy, "wait_healthy", side_effect=[deploy.DeployError("bad"), None]):
            state = Path(folder)
            (state / "backups").mkdir()
            with self.assertRaises(deploy.DeployError):
                deploy.deploy(state, old, new, PREVIOUS, CANDIDATE, "helper", "127.0.0.1", "CA")
            self.assertLess(events.index(("database", "restore")), events.index(
                ("old", "up", "-d", "--pull", "never", "--no-build", "leader")))
            self.assertEqual((state / "failed-sha").read_text(), CANDIDATE)
            self.assertFalse((state / "pending.json").exists())
            self.assertFalse((state / "active").exists())

    def test_success_records_release_before_starting_leader(self):
        old = Mock(directory=Path("/old"))
        new = Mock(directory=Path("/new"))
        with TemporaryDirectory() as folder, patch.object(deploy, "idle", return_value=True), \
                patch.object(deploy, "database"), patch.object(deploy, "wait_healthy") as healthy, \
                patch.object(deploy, "current_revision", return_value=CANDIDATE):
            state = Path(folder)
            (state / "backups").mkdir()

            def compose(*args):
                if args[-1] == "leader":
                    healthy.assert_called_once_with(new, CANDIDATE, "127.0.0.1", "CA")
                    self.assertEqual((state / "active").read_text(), "/new")
                    self.assertTrue((state / "pending.json").exists())

            new.compose.side_effect = compose
            deploy.deploy(state, old, new, PREVIOUS, CANDIDATE, "helper", "127.0.0.1", "CA")
            self.assertFalse((state / "pending.json").exists())
            self.assertEqual(new.compose.call_args.args[-1], "leader")

    def test_sqlite_helper_round_trip_with_wal(self):
        with TemporaryDirectory() as folder:
            db = Path(folder) / "km.sqlite"
            helper = deploy.SQLITE_HELPER.replace("/data/km/km.sqlite", str(db))

            def call(mode, data=None):
                return subprocess.run([sys.executable, "-c", helper, mode], input=data,
                                      check=True, capture_output=True).stdout

            with closing(sqlite3.connect(db)) as conn:
                conn.executescript("""
                    PRAGMA journal_mode=WAL;
                    CREATE TABLE calls (finished_at TEXT);
                    CREATE TABLE schema_migrations (version INTEGER);
                    INSERT INTO schema_migrations VALUES (8);
                    INSERT INTO calls VALUES ('finished');
                """)
                self.assertEqual(call("idle").strip(), b"1")
                snapshot = call("backup")
                conn.execute("INSERT INTO calls VALUES ('')")
                conn.execute("INSERT INTO schema_migrations VALUES (9)")
                conn.commit()
                self.assertEqual(call("idle").strip(), b"0")
                call("restore", snapshot)
                self.assertEqual(call("idle").strip(), b"1")
                self.assertEqual(call("schema").strip(), b"[(8,)]")


if __name__ == "__main__":
    unittest.main()
