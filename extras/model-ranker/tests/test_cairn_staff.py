"""Admission must fail closed before any native start or paid route."""

import copy
import json
import unittest
from datetime import datetime, timezone
from unittest.mock import patch

from model_ranker.cairn_staff import Refused, propose, run


def iso(seconds):
    return datetime.fromtimestamp(seconds, timezone.utc).isoformat()


class AdmissionTests(unittest.TestCase):
    now = 2_000_000_000

    def setUp(self):
        self.scope = dict(repo="/repo", project="p", workspace="/work")
        self.policy = dict(self.scope, schema="model-ranker.staff/1", max_age_seconds=300,
                           assessed_at=iso(self.now - 1), valid_until=iso(self.now + 210),
                           accounts={}, seats={})
        self.inventory = {"launchers": []}
        self.usage = dict(schema="agent-usage-quota-observations/1", purpose="observational_only",
                          generated_at=iso(self.now), stale_after_seconds=600, accounts=[])
        self.base = dict(self.scope, schema="cairn.campaign-staffing/1", snapshot_id="a" * 64,
                         project_revision=1, collection_revision=5, excluded=[],
                         effective_preferences={"roles": {}, "dispatch": False})
        for name in ("lead", "builder", "reviewer", "documentarian"):
            self.seat(name, name, name)
        self.seat("alt", "builder", "slower")

    def window(self, account, name, left=30):
        key = "quota-window/1/" + name
        account["windows"].append(dict(
            window_id=key, identity_state="known", value_state="observed",
            applicability=dict(state="known", kind="provider_pool", ids=[name]),
            remaining_percent=left, freshness="fresh", reset_state="scheduled",
            resets_at=iso(self.now + 3600)))
        self.policy["accounts"][account["account_id"]]["windows"][key] = dict(
            job=500, owner=1500, outside=100, committed=200, review=200, recovery=200)

    def seat(self, name, role, model):
        route = "subscription:" + name
        slot = "launcher:" + name + ":one"
        spec = dict(name=name, subscription_only=True, no_paid_fallback=True, max_concurrent=1,
                    harness="base", model="base", capabilities=[], route=route, workspaces=["/work"],
                    slots=[dict(id="one", capacity_key=name, model=model, harness=name,
                                capabilities=["work"], max_concurrent=1)])
        self.inventory["launchers"].append(dict(
            name=name, repo="/repo", spec=spec, revision=2, active_count=0, online=True,
            health="available", route_ready=True, expires_at=iso(self.now + 90)))
        self.policy["seats"][slot] = dict(
            revision=2, capacity_key=name, harness=name, model=model, route=route,
            roles=[role], account=name, family=name)
        self.policy["accounts"][name] = dict(source_id="provider", windows={})
        account = dict(account_id=name, source_id="provider", observed_at=iso(self.now - 35),
                       collection_failed=False, freshness="fresh", windows=[])
        self.window(account, name)
        self.usage["accounts"].append(account)
        prefs = self.base["effective_preferences"]["roles"].setdefault(role, dict(
            preferred_models=[], required_capabilities=["work"], allowed_routes=[]))
        prefs["preferred_models"].append(model)
        prefs["allowed_routes"].append(route)

    def choose(self):
        return propose(self.policy, self.base, self.inventory, self.usage, self.now)

    def test_native_override_and_review(self):
        plan = self.choose()
        self.assertTrue(plan["overrides"]["require_cross_model_review"])
        self.assertEqual(plan["overrides"]["roles"]["builder"], {
            "required_harness": "builder", "required_model": "builder",
            "allowed_routes": ["subscription:builder"]})
        self.assertEqual(plan["team"]["builder"]["rank"], 1)
        self.assertEqual(plan["team"]["builder"]["candidate_id"], "launcher:builder:one")
        self.assertEqual(len(plan["team"]), 4)

    def test_round_down_never_add_windows(self):
        self.window(self.usage["accounts"][1], "short", 26.999)
        plan = self.choose()
        self.assertEqual(plan["team"]["builder"]["model"], "slower")
        self.assertIn("insufficient quota", json.dumps(plan["skipped"]))
        self.usage["accounts"][1]["windows"][1]["remaining_percent"] = 27
        self.assertEqual(self.choose()["team"]["builder"]["rank"], 1)

    def test_shared_debit_is_not_available_twice(self):
        self.policy["seats"]["launcher:builder:one"]["account"] = "lead"
        self.assertEqual(self.choose()["team"]["builder"]["rank"], 2)

    def test_stale_or_ambiguous_only_removes_affected_account(self):
        row = self.usage["accounts"][1]
        original = copy.deepcopy(row)
        for changes in (dict(source_id="another"), dict(freshness="stale"), dict(collection_failed=0),
                        dict(observed_at=iso(self.now + 1)), dict(observed_at=iso(self.now - 301)),
                        dict(windows=[]), dict(windows=original["windows"] * 2)):
            self.usage["accounts"][1] = dict(original, **changes)
            self.assertEqual(self.choose()["team"]["builder"]["model"], "slower")
        for bad in (dict(remaining_percent=True), dict(remaining_percent=None), dict(value_state="unknown"),
                    dict(remaining_percent=101), dict(identity_state="unknown"), dict(window_id=None),
                    dict(applicability={"state": "unknown"}), dict(freshness="stale"), dict(reset_state="unknown"),
                    dict(resets_at=iso(self.now)), dict(resets_at=iso(self.now - 60))):
            self.usage["accounts"][1] = dict(original, windows=[dict(original["windows"][0], **bad)])
            self.assertEqual(self.choose()["team"]["builder"]["model"], "slower")

    def test_excluded_and_busy_seats(self):
        self.base["excluded"] = [dict(candidate_id="launcher:builder:one", reason="capacity_held")]
        self.assertEqual(self.choose()["team"]["builder"]["rank"], 2)
        self.inventory["launchers"][-1]["active_count"] = 1
        with self.assertRaises(Refused):
            self.choose()

    def test_no_paid_route_or_drift(self):
        seat = self.inventory["launchers"][0]
        for obj, key, value in (
            (seat, "revision", 3), (seat, "online", False), (seat, "health", "blocked"),
            (seat, "route_ready", 1), (seat, "expires_at", iso(self.now)),
            (seat["spec"], "subscription_only", False), (seat["spec"], "no_paid_fallback", False),
            (seat["spec"], "workspaces", ["/other"]), (seat["spec"]["slots"][0], "model", "other"),
            (seat["spec"]["slots"][0], "capacity_key", "other"),
            (seat["spec"]["slots"][0], "capabilities", ["other"]),
            (self.policy, "assessed_at", iso(self.now - 999)),
            (self.policy, "valid_until", iso(self.now)), (self.usage, "purpose", "other"),
            (self.usage, "generated_at", iso(self.now - 1200)), (self.base, "project", "other")
        ):
            with self.subTest(key=key), patch.dict(obj, {key: value}), self.assertRaises(Refused):
                self.choose()
        seat["spec"]["route"] = self.policy["seats"]["launcher:lead:one"]["route"] = "paid"
        self.base["effective_preferences"]["roles"]["lead"]["allowed_routes"] = ["paid"]
        with self.assertRaises(Refused):
            self.choose()

    def test_hard_model_and_independence(self):
        self.base["effective_preferences"]["roles"]["builder"]["required_model"] = "builder"
        self.policy["seats"]["launcher:builder:one"]["family"] = "reviewer"
        with self.assertRaises(Refused):
            self.choose()

    def test_require_authoritative_roster_match_and_stable_snapshot(self):
        pinned = dict(self.base, ready=True, snapshot_id="b" * 64, blockers=[],
                      assignments=[dict(role=r, **details) for r, details in self.choose()["team"].items()])
        pinned["effective_preferences"] = dict(self.base["effective_preferences"], require_cross_model_review=True)
        calls = []

        def read(action, overrides=None):
            calls.append(action)
            if action == "launchers":
                return self.inventory
            return pinned if overrides else self.base

        observe = lambda: self.usage
        clock = lambda: self.now
        plan = run(self.policy, read, observe, clock)
        self.assertEqual(plan["snapshot_id"], "b" * 64)
        self.assertFalse(plan["rechecked"])
        self.assertTrue(run(self.policy, read, observe, clock, plan)["rechecked"])
        self.assertEqual(set(calls), {"preview", "launchers"})
        for delay in [-1, 90, 300]:
            with self.assertRaises(Refused):
                run(self.policy, read, observe, iter([self.now, self.now + delay]).__next__, plan)
        for obj, key, value in (
            (pinned["effective_preferences"], "require_cross_model_review", False),
            (pinned, "ready", False), (pinned, "snapshot_id", "c" * 64),
            (pinned, "assignments", pinned["assignments"][:3]),
            (pinned["assignments"][0], "candidate_id", "launcher:other:one"),
            (pinned["assignments"][1], "route_id", "subscription:other"),
            (pinned, "collection_revision", 6), (pinned, "workspace", "/other"),
            (self.policy, "valid_until", iso(self.now + 130)),
        ):
            with self.subTest(key=key), patch.dict(obj, {key: value}), self.assertRaises(Refused):
                run(self.policy, read, observe, clock, plan)

    def test_unknown_or_new_scope_stops_an_affected_account(self):
        row = self.usage["accounts"][0]
        row["windows"].append(dict(window_id=None, identity_state="unknown"))
        with self.assertRaises(Refused):
            self.choose()
        row["windows"][-1]["window_id"] = "new"
        with self.assertRaises(Refused):
            self.choose()

    def test_omitting_a_cost_or_reserve_is_not_free(self):
        estimate = self.policy["accounts"]["lead"]["windows"]["quota-window/1/lead"]
        for k in list(estimate):
            with patch.dict(estimate, {k: False}), self.assertRaises(Refused):
                self.choose()
        self.usage["accounts"].append(self.usage["accounts"][0])
        with self.assertRaises(Refused):
            self.choose()

    def test_command_only_calls_native_reads_and_rechecks_override(self):
        from model_ranker.cli import main
        import contextlib
        import io
        from types import SimpleNamespace
        pinned = dict(self.base, ready=True, snapshot_id="c" * 64, blockers=[],
                      assignments=[dict(role=r, **details) for r, details in self.choose()["team"].items()])
        pinned["effective_preferences"] = dict(self.base["effective_preferences"], require_cross_model_review=True)
        commands = []

        def execute(cmd, **kwargs):
            commands.append(cmd[2])
            self.assertEqual(cmd[:2], ["cairn", "campaign"])
            self.assertIn("--session", cmd)
            data = self.inventory if cmd[2] == "launchers" else self.base
            if "--override-file" in cmd:
                self.assertEqual(cmd[-1], "-")
                self.assertEqual(json.loads(kwargs["input"]), self.choose()["overrides"])
                data = pinned
            return SimpleNamespace(returncode=0, stdout=json.dumps({"ok": True, "data": data}))

        with patch("subprocess.run", side_effect=execute), patch("time.time", return_value=self.now), \
                patch("model_ranker.cairn_staff._observe", return_value=self.usage), \
                patch("pathlib.Path.read_text", return_value=json.dumps(self.policy)), \
                contextlib.redirect_stdout(io.StringIO()) as out:
            rc = main(["staff", "--policy", "approval.json", "--token-file", "unused", "--session", "agent:exec"])
        self.assertEqual(rc, 0, out.getvalue())
        self.assertEqual(commands, ["preview", "launchers", "preview"])
        self.assertFalse(json.loads(out.getvalue())["rechecked"])
