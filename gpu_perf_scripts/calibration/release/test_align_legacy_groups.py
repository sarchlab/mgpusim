"""Run the integration check only against a disposable calibration database."""

import os
import unittest
from unittest.mock import patch

import psycopg
from psycopg.types.json import Json

import align_legacy_groups as legacy

ADMIN = os.environ.get("CALIBRATION_REPORT_TEST_ADMIN_DSN")


class LegacyGroups(unittest.TestCase):
    def test_split(self):
        result = legacy.classify({"altis_cfd", "cache_latency", "instruction_cost"})
        self.assertEqual(result, {"altis_cfd": "full", "cache_latency": "micro",
                                  "instruction_cost": "micro"})
        with self.assertRaises(ValueError):
            legacy.classify(set(result) | {"unknown"})
        with self.assertRaises(ValueError):
            legacy.align(None, "mgpusim-mi300x-v5.4.0")

    @unittest.skipUnless(ADMIN, "requires disposable calibration-report database")
    def test_repair(self):
        key = "test-legacy-groups"
        report = {"title": "test", "description": "", "live": True,
                  "groups": {"mi300x": {"name": "MI300X"}}}
        meta = {"scaling_param": "n", "params": {"n": {"unit": ""}},
                "values": {"sim": {"name": "Time", "unit": "ns", "role": "simulator_output"}}}
        benches = {"altis_cfd": meta, "instruction_cost": meta}
        points = [{"benchmark": name, "group": "mi300x", "non_scaling_params": {},
                   "x": 1, "values": {"sim": i}} for i, name in enumerate(benches, 1)]
        with psycopg.connect(ADMIN) as db, patch.object(legacy, "RUNS", (key,)):
            db.execute("SELECT cr.open_run(%s,%s,%s,%s,%s)",
                       (key, Json(report), Json(benches),
                        Json({"total": 2, "completed": 0, "running": 0}), "mgpusim"))
            db.execute("SELECT cr.put_points(%s,%s,NULL)", (key, Json(points)))
            with self.assertRaises(ValueError):
                legacy.align(db, key, True)
            db.execute("SELECT cr.finish_run(%s, 'completed', NULL)", (key,))

            def snapshot():
                return db.execute("""
                    SELECT g.id, g.key, g.headline, r.state, r.progress, r.updated_at,
                           pl.id, p.id, o.*
                    FROM cr.runs r JOIN cr.groups g ON g.run_id = r.id
                    JOIN cr.plots pl ON pl.group_id = g.id
                    JOIN cr.points p ON p.plot_id = pl.id AND p.group_id = g.id
                    JOIN cr.observations o ON o.point_id = p.id
                    WHERE r.key = %s ORDER BY o.value""", (key,)).fetchall()

            before = snapshot()
            legacy.align(db, key)
            self.assertEqual(snapshot(), before)
            legacy.align(db, key, True)
            after = snapshot()
            self.assertEqual([r[1:3] for r in after], [("full", True), ("micro", False)])
            self.assertTrue(all(r[0] != before[0][0] for r in after))
            self.assertEqual([r[3:] for r in after], [r[3:] for r in before])
            self.assertEqual(legacy.align(db, key, True), "already grouped")
            db.rollback()
