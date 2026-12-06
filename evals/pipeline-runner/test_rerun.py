"""Внешняя приёмка по сохранённому состоянию прогона. См. docs/km-evaluation.md."""

import unittest
from unittest.mock import Mock

from db import DB
from engine import Engine
from gitlab_client import GitLabClient


class RerunAcceptance(unittest.TestCase):
    def setUp(self):
        self.db = DB(":memory:")
        self.run_id = self.db.create_run("acceptance", workers=1)
        gitlab = Mock(spec=GitLabClient)
        gitlab.create_pipeline.return_value = {"id": 1}
        gitlab.get_pipeline.return_value = {"status": "success"}
        config = dict(kilo_bin="/unused/kilo", gitlab_project_id=1,
                      gitlab_ref="develop", pipeline_timeout=10)
        self.engine = Engine(config, self.db, gitlab)

    def add_item(self, name):
        return self.db.create_item(self.run_id, name, {}, "", "")

    def finish_item(self, item_id):
        result = self.engine.rerun_pipeline(self.db.get_item(item_id))
        self.assertEqual(result["result"], "ok")
        self.assertEqual(self.db.get_item(item_id)["status"], "success")

    def test_last_item_completes_run(self):
        self.finish_item(self.add_item("first"))
        self.assertEqual(self.db.get_run(self.run_id)["status"], "done")

    def test_pending_item_keeps_run_open(self):
        first = self.add_item("first")
        self.add_item("second")
        self.finish_item(first)
        self.assertEqual(self.db.get_run(self.run_id)["status"], "running")


if __name__ == "__main__":
    unittest.main()
