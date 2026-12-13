import json
import sys
import unittest
from pathlib import Path
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tools"))
import waxprep_governance as g

class GovernanceTests(unittest.TestCase):
    def setUp(self):
        self.roadmap = g.load_json(g.ROADMAP)
        self.decisions = g.load_json(g.DECISIONS)

    def test_current_roadmap_index_has_20_ordered_stages(self):
        self.assertEqual(g.validate_roadmap(self.roadmap), 20)

    def test_rejects_missing_stage(self):
        with self.assertRaisesRegex(g.GovernanceError, "exactly 20"):
            g.validate_roadmap({**self.roadmap, "stages": self.roadmap["stages"][:-1]})

    def test_rejects_reordered_or_skipped_stage(self):
        data = json.loads(json.dumps(self.roadmap))
        data["stages"][1]["id"] = "03"
        with self.assertRaisesRegex(g.GovernanceError, "must have id 01"):
            g.validate_roadmap(data)

    def test_rejects_empty_stage_title(self):
        data = json.loads(json.dumps(self.roadmap))
        data["stages"][0]["name"] = "  "
        with self.assertRaisesRegex(g.GovernanceError, "non-empty name"):
            g.validate_roadmap(data)

    def test_rejects_wrong_source_and_missing_provenance_flag(self):
        with self.assertRaisesRegex(g.GovernanceError, "source must identify"):
            g.validate_roadmap({**self.roadmap, "source": "old-roadmap.md"})
        with self.assertRaisesRegex(g.GovernanceError, "availability must be explicit"):
            g.validate_roadmap({**self.roadmap, "source_available_in_checkout": True})

    def test_decisions_are_traceable(self):
        self.assertEqual(g.validate_decisions(self.decisions), 2)

    def test_rejects_duplicate_decisions(self):
        with self.assertRaisesRegex(g.GovernanceError, "duplicate decision id"):
            g.validate_decisions({"decisions": self.decisions["decisions"] * 2})

    def test_rejects_unknown_status(self):
        record = dict(self.decisions["decisions"][0], status="approved-ish")
        with self.assertRaisesRegex(g.GovernanceError, "invalid status"):
            g.validate_decisions({"decisions": [record]})

    def test_rejects_missing_evidence(self):
        record = dict(self.decisions["decisions"][0])
        del record["evidence"]
        with self.assertRaisesRegex(g.GovernanceError, "missing: evidence"):
            g.validate_decisions({"decisions": [record]})

if __name__ == "__main__":
    unittest.main()
