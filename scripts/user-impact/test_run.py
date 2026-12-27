"""Run with: python3 -m unittest discover scripts/user-impact"""

from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path

import run

SOUND = {
    "name": "sound",
    "summary": "A version with no fault.",
    "clients": 80,
    "share_percent": 50,
    "requests_per_client": 2,
    "drop_requests": False,
    "fail_status": 0,
    "fail_percent": 0,
}


def sample_run(**overrides: object) -> dict:
    return {
        "scenario": "answers-500",
        "repetition": 1,
        "end_reason": "too_many_errors",
        "seconds": 1.5,
        "requests": 20,
        "failed_requests": 20,
        "user_errors": 20,
        "affected_clients": 12,
        "affected_clients_at_least": False,
        "rescued": 0,
        **overrides,
    }


class ScenarioTest(unittest.TestCase):
    def test_shipped_scenarios_include_one_without_a_fault(self) -> None:
        scenarios = run.load_scenarios(run.SCENARIOS)
        self.assertGreaterEqual(len(scenarios), 3)
        sound = [item for item in scenarios if not item["drop_requests"] and item["fail_status"] == 0]
        self.assertEqual(sound, [item for item in scenarios if item["name"] == "sound"])
        self.assertIn("drops-every-request", [item["name"] for item in scenarios])
        self.assertIn("answers-500", [item["name"] for item in scenarios])

    def test_a_new_file_is_a_new_scenario(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory)
            (path / "extra.json").write_text(json.dumps({**SOUND, "name": "extra"}))
            (path / "sound.json").write_text(json.dumps(SOUND))
            loaded = run.load_scenarios(path)
        self.assertEqual([item["name"] for item in loaded], ["extra", "sound"])

    def test_rejects_a_fault_that_the_mock_would_ignore(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "bad.json"
            path.write_text(json.dumps({**SOUND, "fail_percent": 10}))
            with self.assertRaisesRegex(ValueError, "fail_percent"):
                run.load_scenarios(path.parent)

    def test_environment_leaves_an_unused_status_unset(self) -> None:
        self.assertEqual(run.scenario_env(SOUND)["FAIL_STATUS"], "")
        self.assertEqual(run.scenario_env(SOUND)["FAIL_PERCENT"], "")
        failing = {**SOUND, "fail_status": 500, "fail_percent": 10}
        self.assertEqual(run.scenario_env(failing), {
            "DROP_REQUESTS": "false", "FAIL_STATUS": "500", "FAIL_PERCENT": "10",
        })


class ReportTest(unittest.TestCase):
    def test_seconds_use_the_proxy_timestamps(self) -> None:
        self.assertIsNone(run.seconds_until_end("2026-12-15T10:00:00Z", ""))
        self.assertEqual(run.seconds_until_end("2026-12-15T10:00:00Z", "2026-12-15T10:00:01.500Z"), 1.5)

    def test_spread_is_lowest_median_and_highest(self) -> None:
        self.assertEqual(run.spread([1, 3, 2]), {"min": 1.0, "median": 2.0, "max": 3.0})
        self.assertEqual(run.spread([1, 2, 3, 4])["median"], 2.5)

    def test_report_contains_the_settings_version_and_spread(self) -> None:
        runs = [
            sample_run(repetition=1, seconds=1.0, failed_requests=18, user_errors=18, affected_clients=10),
            sample_run(repetition=2, seconds=2.0, failed_requests=22, user_errors=22, affected_clients=14),
        ]
        sound = sample_run(
            scenario="sound", repetition=1, end_reason="", seconds=None,
            failed_requests=0, user_errors=0, affected_clients=0, requests=160,
        )
        report = run.render_report({
            "started_at": "2026-12-27T00:00:00Z",
            "commit": "abc123",
            "version": "dev",
            "machine": "test",
            "runs_per_scenario": 2,
            "scenarios": [
                {**SOUND, "name": "answers-500", "summary": "Answers 500.", "fail_status": 500, "fail_percent": 100},
                SOUND,
            ],
            "runs": runs + [sound],
        })
        self.assertIn("Commit `abc123`", report)
        self.assertIn("Tryout `dev`", report)
        self.assertIn("| answers-500 | yes | 1.500 (1.000–2.000) | 20 (18–22) | 20 (18–22) | 12 (10–14) |", report)
        self.assertIn("| sound | no | still running | 0 (0–0) | 0 (0–0) | 0 (0–0) |", report)
        self.assertIn("| sound | 80 | 50% | 2 | none | A version with no fault. |", report)
        self.assertIn("HTTP 500 on 100% of /", report)
        self.assertIn("containers were removed afterwards", report)


if __name__ == "__main__":
    unittest.main()
