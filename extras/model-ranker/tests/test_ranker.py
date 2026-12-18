"""Unit tests for normalization, AA parsing, matching, ranking, and rendering."""

from __future__ import annotations

import json
import unittest

from model_ranker.aa_fetch import (
    AAFetchError,
    parse_coding_agents_page,
    parse_models_leaderboard,
)
from model_ranker.cairn_sync import extract_preferred_models, merge_cairn_preferences
from model_ranker.models import AACodingAgentEntry, AAIntelligenceEntry, SubscribedModel
from model_ranker.normalize import (
    canonical_release_key,
    extract_effort_from_label,
    extract_effort_from_slug,
)
from model_ranker.ranker import build_ranking_report
from model_ranker.render import render_markdown


class TestNormalize(unittest.TestCase):
    def test_release_keys(self) -> None:
        self.assertEqual(canonical_release_key("GPT-6.3 Astra"), "gpt-6.3-astra")
        self.assertEqual(canonical_release_key("gpt-6.3-astra"), "gpt-6.3-astra")
        self.assertEqual(canonical_release_key("Claude Fable 5.2"), "claude-fable-5.2")
        self.assertEqual(canonical_release_key("claude-fable-5-2[1m]"), "claude-fable-5.2")
        self.assertEqual(canonical_release_key("Gemini 4 Hydrogen"), "gemini-4-hydrogen")
        self.assertEqual(canonical_release_key("Muse Wonder Full"), "muse-wonder-full")
        self.assertEqual(canonical_release_key("muse-wonder-full-1.0"), "muse-wonder-full")
        self.assertEqual(canonical_release_key("Muse Wonder"), "muse-wonder")
        self.assertEqual(canonical_release_key("muse-wonder-1.0"), "muse-wonder")
        self.assertEqual(canonical_release_key("claude-haiku-4-5-20251001"), "claude-haiku-4.5")

    def test_effort_extraction(self) -> None:
        self.assertEqual(
            extract_effort_from_label("Claude Fable 5.2 Max, Default Fallback"),
            ("Claude Fable 5.2", "max"),
        )
        self.assertEqual(
            extract_effort_from_label("Gemini 4 Neon Xhigh"),
            ("Gemini 4 Neon", "xhigh"),
        )
        self.assertEqual(
            extract_effort_from_slug("gemini-4-hydrogen-high"),
            ("gemini-4-hydrogen", "high"),
        )
        self.assertEqual(
            extract_effort_from_slug("gpt-6.2-sol"),
            ("gpt-6.2-sol", None),
        )


class TestAAFetch(unittest.TestCase):
    def test_parse_models_leaderboard(self) -> None:
        html = """
        <table>
          <tr><th>Model</th><th>Artificial Analysis Intelligence Index</th><th>Cost per Task USD</th><th>Time</th><th>Latency</th><th>Context</th></tr>
          <tr><td>Claude Fable 5.2 Max, Default Fallback</td><td>62</td><td>$32.63</td><td>51.1</td><td>257.7</td><td>1M</td></tr>
          <tr><td>GPT-6.2 Sol Max</td><td>54</td><td>$1.14</td><td>11.9</td><td>122.2</td><td>1M</td></tr>
        </table>
        """
        entries = parse_models_leaderboard(html)
        self.assertEqual(len(entries), 2)
        self.assertEqual(entries[0].release_key, "claude-fable-5.2")
        self.assertEqual(entries[0].effort, "max")
        self.assertEqual(entries[0].intelligence_index, 62.0)
        self.assertEqual(entries[0].cost_per_task_usd, 32.63)
        self.assertEqual(entries[1].release_key, "gpt-6.2-sol")
        self.assertEqual(entries[1].cost_per_task_usd, 1.14)

    def test_parse_models_empty_raises(self) -> None:
        with self.assertRaises(AAFetchError):
            parse_models_leaderboard("<html><body>No table</body></html>")

    def test_parse_coding_agents_rsc(self) -> None:
        payload = {
            "rows": [
                {
                    "id": "r1",
                    "agentSlug": "codex",
                    "agentName": "Codex",
                    "model": {
                        "name": "GPT-6.3 Astra (Max)",
                        "release": {"shortName": "GPT-6.3 Astra"},
                        "effort": {"slug": "max"},
                    },
                    "indexScore": 0.5529,
                    "mean": {"costUsd": 6.20, "agentWallTimeSec": 1360.0},
                    "isDefault": True,
                },
                {
                    "id": "r2",
                    "agentSlug": "muse-code",
                    "agentName": "Muse Code",
                    "model": {
                        "name": "Muse Wonder Full (Max)",
                        "release": {"shortName": "Muse Wonder Full"},
                        "effort": {"slug": "max"},
                    },
                    "indexScore": 0.5448,
                    "mean": {"costUsd": None},
                },
            ],
            "benchmarkRows": [
                {
                    "id": "b1",
                    "agentSlug": "codex",
                    "agentName": "Codex",
                    "model": {
                        "name": "GPT-6.2 Sol (High)",
                        "release": {"shortName": "GPT-6.2 Sol"},
                        "effort": {"slug": "high"},
                    },
                    "indexScore": 0.4746,
                    "mean": {"costUsd": 0.76},
                }
            ],
        }
        encoded = json.dumps(json.dumps(payload))
        html = f'<script>self.__next_f.push([1,{encoded}])</script>'
        entries = parse_coding_agents_page(html)
        self.assertEqual(len(entries), 3)
        by_key = {(e.agent_slug, e.release_key, e.effort): e for e in entries}
        self.assertAlmostEqual(by_key[("codex", "gpt-6.3-astra", "max")].coding_agent_score, 0.5529)
        self.assertIsNone(by_key[("muse-code", "muse-wonder-full", "max")].cost_usd)
        self.assertAlmostEqual(by_key[("codex", "gpt-6.2-sol", "high")].cost_usd or 0.0, 0.76)


class TestRanker(unittest.TestCase):
    def test_role_rankings_and_worker_floor(self) -> None:
        subscribed = [
            SubscribedModel("claude", "claude-fable-5-2", "claude-fable-5.2", "Claude Fable 5.2", "xhigh"),
            SubscribedModel("codex", "gpt-6.3-astra", "gpt-6.3-astra", "GPT-6.3 Astra", "max"),
            SubscribedModel("codex", "gpt-6.2-sol", "gpt-6.2-sol", "GPT-6.2 Sol", "high"),
            SubscribedModel("codex", "gpt-6-luna", "gpt-6-luna", "GPT-6 Luna", "max"),
            SubscribedModel("agy", "gemini-4-neon-xhigh", "gemini-4-neon", "Gemini 4 Neon", "xhigh"),
            SubscribedModel("muse", "muse-wonder-full-1.0", "muse-wonder-full", "Muse Wonder Full", "max"),
            SubscribedModel("agy", "gemini-unknown-high", "gemini-unknown", "Unknown", "high"),
        ]
        intel = [
            AAIntelligenceEntry("Claude Fable 5.2 Xhigh", "claude-fable-5.2", "xhigh", 62.0, 14.83),
            AAIntelligenceEntry("GPT-6.3 Astra Max", "gpt-6.3-astra", "max", 61.0, 8.06),
            AAIntelligenceEntry("Gemini 4 Neon Xhigh", "gemini-4-neon", "xhigh", 59.0, 7.52),
            AAIntelligenceEntry("GPT-6.2 Sol High", "gpt-6.2-sol", "high", 52.0, 0.90),
        ]
        coding = [
            AACodingAgentEntry("antigravity-cli", "Antigravity", "Gemini 4 Neon (Xhigh)", "Gemini 4 Neon", "gemini-4-neon", "xhigh", 0.5864, 6.86),
            AACodingAgentEntry("claude-code", "Claude Code", "Claude Fable 5.2 (Xhigh)", "Claude Fable 5.2", "claude-fable-5.2", "xhigh", 0.5847, 15.47),
            AACodingAgentEntry("codex", "Codex", "GPT-6.3 Astra (Max)", "GPT-6.3 Astra", "gpt-6.3-astra", "max", 0.5529, 6.20),
            AACodingAgentEntry("muse-code", "Muse Code", "Muse Wonder Full (Max)", "Muse Wonder Full", "muse-wonder-full", "max", 0.5448, None),
            AACodingAgentEntry("codex", "Codex", "GPT-6.2 Sol (High)", "GPT-6.2 Sol", "gpt-6.2-sol", "high", 0.4746, 0.76),
            AACodingAgentEntry("codex", "Codex", "GPT-6 Luna (Max)", "GPT-6 Luna", "gpt-6-luna", "max", 0.2589, 0.19),
        ]

        report = build_ranking_report(subscribed, intel, coding)

        # Leads: highest AA Intelligence Index -> Fable 5.2 (62), Astra (61), Neon (59), Sol (52)
        self.assertEqual([c.release_key for c in report.leads], ["claude-fable-5.2", "gpt-6.3-astra", "gemini-4-neon", "gpt-6.2-sol"])

        # Reviewers: highest Coding Agent score -> Neon (0.5864), Fable (0.5847), Astra (0.5529), Muse Wonder Full (0.5448), Sol (0.4746), Luna (0.2589)
        self.assertEqual(report.reviewers[0].release_key, "gemini-4-neon")
        self.assertEqual(report.reviewers[1].release_key, "claude-fable-5.2")

        # Workers: floor = max(0.40, 0.5864 - 0.15) = 0.4364 -> Sol wins ($0.76 / 0.4746 = $1.60/solved)
        self.assertEqual(report.workers[0].release_key, "gpt-6.2-sol")
        worker_keys = [c.release_key for c in report.workers]
        self.assertNotIn("gpt-6-luna", worker_keys)
        self.assertNotIn("muse-wonder-full", worker_keys)

        excluded_models = {e.model_id: e.reason for e in report.worker_excluded}
        self.assertIn("gpt-6-luna", excluded_models)
        self.assertIn("muse-wonder-full-1.0", excluded_models)
        self.assertEqual([u.model_id for u in report.unscored], ["gemini-unknown-high"])

        md = render_markdown(report)
        self.assertIn("## Workers", md)
        self.assertIn("gpt-6.2-sol", md)

    def test_workers_keep_multiple_efforts(self) -> None:
        subscribed = [
            SubscribedModel("codex", "gpt-6.2-sol", "gpt-6.2-sol", "GPT-6.2 Sol", "medium"),
            SubscribedModel("codex", "gpt-6.2-sol", "gpt-6.2-sol", "GPT-6.2 Sol", "high"),
        ]
        coding = [
            AACodingAgentEntry("codex", "Codex", "GPT-6.2 Sol (Medium)", "GPT-6.2 Sol", "gpt-6.2-sol", "medium", 0.4535, 0.57),
            AACodingAgentEntry("codex", "Codex", "GPT-6.2 Sol (High)", "GPT-6.2 Sol", "gpt-6.2-sol", "high", 0.4746, 0.76),
        ]
        report = build_ranking_report(subscribed, [], coding)
        self.assertEqual([(w.model_id, w.effort) for w in report.workers], [
            ("gpt-6.2-sol", "medium"),
            ("gpt-6.2-sol", "high"),
        ])

    def test_cairn_preference_merge_preserves_other_fields(self) -> None:
        current = {
            "require_cross_model_review": True,
            "dispatch": False,
            "roles": {
                "builder": {
                    "required_capabilities": ["coding"],
                    "allowed_routes": ["subscription:codex"],
                    "preferred_models": ["old-model"],
                },
                "lead": {"preferred_models": ["old-lead"]},
                "reviewer": {"required_capabilities": ["review"], "preferred_models": ["old-rev"]},
                "documentarian": {"preferred_models": ["old-doc"]},
                "dispatch": {"preferred_models": ["old-disp"]},
            },
        }
        report_dict = {
            "workers": [
                {"model_id": "gpt-6.2-sol", "effort": "medium"},
                {"model_id": "gpt-6.2-sol", "effort": "high"},
                {"model_id": "gemini-4-hydrogen-high", "effort": "high"},
            ],
            "leads": [{"model_id": "claude-fable-5-2"}, {"model_id": "gpt-6.3-astra"}],
            "reviewers": [{"model_id": "gemini-4-neon-xhigh"}, {"model_id": "claude-fable-5-2"}],
        }
        merged, updated = merge_cairn_preferences(current, report_dict, max_models=12)
        self.assertEqual(updated["builder"], ["gpt-6.2-sol", "gemini-4-hydrogen-high"])
        self.assertEqual(updated["documentarian"], ["gpt-6.2-sol", "gemini-4-hydrogen-high"])
        self.assertEqual(updated["lead"], ["claude-fable-5-2", "gpt-6.3-astra"])
        self.assertEqual(updated["dispatch"], ["claude-fable-5-2", "gpt-6.3-astra"])
        self.assertEqual(updated["reviewer"], ["gemini-4-neon-xhigh", "claude-fable-5-2"])
        # Preserved fields
        self.assertEqual(merged["roles"]["builder"]["required_capabilities"], ["coding"])
        self.assertEqual(merged["roles"]["builder"]["allowed_routes"], ["subscription:codex"])
        self.assertTrue(merged["require_cross_model_review"])

        # Idempotent on second merge
        _, updated2 = merge_cairn_preferences(merged, report_dict, max_models=12)
        self.assertEqual(updated2, {})

        # Capped at Cairn's hard max of 16
        many = [{"model_id": f"m-{i}"} for i in range(25)]
        self.assertEqual(len(extract_preferred_models(many, max_models=25)), 16)


if __name__ == "__main__":
    unittest.main()
