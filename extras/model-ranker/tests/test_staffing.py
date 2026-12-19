from dataclasses import replace
import unittest

from model_ranker.cairn_sync import merge_cairn_preferences
from model_ranker.staffing import Candidate, Quota, Role, preview, revalidate


def candidate(model, slot, pool, *, harness="codex", units=3):
    return Candidate(
        model, harness, slot, slot, "subscription", frozenset({"build", "review"}),
        frozenset({"tool"}), ((pool, units),), True, model,
    )


class StaffingTests(unittest.TestCase):
    def setUp(self):
        self.build = Role("build", ("top", "alternate"), frozenset({"tool"}))
        self.review = Role("review", ("top",))
        self.inputs = {"now": 100, "max_age": 10, "distinct_models": (), "max_concurrent": {}}
        self.top = candidate("top", "b", "shared", harness="other")
        self.alt = candidate("alternate", "a", "separate")
        self.quota = Quota(95, 110, 10, 1, 1, 2, 1)

    def test_model_rank_precedes_harness_and_is_reproducible(self):
        quotas = {"shared": self.quota, "separate": self.quota}
        result = preview([self.build], [self.alt, self.top], quotas, **self.inputs)
        self.assertEqual(result.admission, (("build", self.top),))
        self.assertEqual(result, preview([self.build], [self.top, self.alt], quotas, **self.inputs))

    def test_consumes_synced_role_order(self):
        report = {"workers": [{"model_id": "alternate"}, {"model_id": "top"}]}
        preferences, _ = merge_cairn_preferences({}, report)
        models = preferences["roles"]["builder"]["preferred_models"]
        build = replace(self.build, preferred_models=tuple(models))
        quotas = {"shared": self.quota, "separate": self.quota}
        result = preview([build], [self.top, self.alt], quotas, **self.inputs)
        self.assertEqual(result.admission, (("build", self.alt),))

    def test_prefer_alternate_account_over_lower_rank(self):
        second = replace(self.top, account="second", slot="c", demand=(("second", 3),))
        quotas = {"shared": replace(self.quota, remaining=6),
                  "second": self.quota, "separate": self.quota}
        result = preview([self.build], [second, self.alt, self.top], quotas, **self.inputs)
        self.assertEqual(result.admission, (("build", second),))
        self.assertIn("insufficient quota", result.skipped[0].reason)

    def test_shared_pool_requires_joint_backtracking(self):
        review = replace(self.top, account="review", slot="c", demand=(("shared", 4),))
        quotas = {"shared": self.quota, "separate": self.quota}
        roles = [self.build, replace(self.review, account="review")]
        result = preview(roles, [self.top, review, self.alt], quotas, **self.inputs)
        self.assertEqual(result.admission, (("build", self.alt), ("review", review)))
        self.assertIn("insufficient quota after reserves in shared", [skip.reason for skip in result.skipped])
        self.assertFalse(preview(roles, [self.top, review], quotas, **self.inputs).admission)

    def test_slot_contention_and_cross_model_identity(self):
        alias = replace(self.top, model="alias")
        review = replace(self.review, preferred_models=("alias",))
        quotas = {"shared": self.quota, "separate": self.quota}
        result = preview([self.build, review], [self.top, alias, self.alt], quotas, **self.inputs)
        self.assertEqual(result.admission[0][1], self.alt)
        alias = replace(alias, slot="c")
        result = preview([self.build, review], [self.top, alias, self.alt], quotas,
                         **{**self.inputs, "distinct_models": (("build", "review"),)})
        self.assertEqual(result.admission[0][1], self.alt)

    def test_missing_stale_failed_and_future_quota_stop_entire_preview(self):
        cases = [
            (None, "missing"),
            (replace(self.quota, observed_at=89), "stale"),
            (replace(self.quota, observed_at=101), "invalid"),
            (replace(self.quota, ok=False), "failed"),
        ]
        for reading, reason in cases:
            with self.subTest(reason=reason):
                quotas = {"separate": self.quota}
                if reading is not None:
                    quotas["shared"] = reading
                result = preview([self.build], [self.top, self.alt], quotas, **self.inputs)
                self.assertIn(reason, result.refusal)
                self.assertFalse(result.admission)

    def test_unranked_unauthorized_paid_and_missing_capability_are_ineligible(self):
        rejected = [
            replace(self.top, model="unranked"),
            replace(self.top, authorized_roles=frozenset()),
            replace(self.top, route="api"),
            replace(self.top, capabilities=frozenset()),
            replace(self.top, available=False),
        ]
        for entry in rejected:
            with self.subTest(entry=entry):
                result = preview([self.build], [entry, self.alt], {"separate": self.quota},
                                 **self.inputs)
                self.assertEqual(result.admission, (("build", self.alt),))
                self.assertEqual(len(result.skipped), 1)

    def test_hard_selector_can_pin_unranked_model(self):
        unranked = replace(self.top, model="fixed")
        role = replace(self.build, model="fixed", harness="other", account="b", slot="b")
        result = preview([role], [unranked, self.alt], {"shared": self.quota}, **self.inputs)
        self.assertEqual(result.admission, (("build", unranked),))

    def test_dispatch_revalidates_and_requires_new_reading_after_reset(self):
        quotas = {"shared": self.quota, "separate": replace(self.quota, resets_at=130)}
        roles = [self.build]
        candidates = [self.top, self.alt]
        expected = preview(roles, candidates, quotas, **self.inputs)
        after_reset = {**self.inputs, "now": 110}
        self.assertIn("stale", revalidate(expected, roles, candidates, quotas, **after_reset).refusal)
        quotas = {pool: replace(quota, observed_at=110, resets_at=130)
                  for pool, quota in quotas.items()}
        self.assertEqual(revalidate(expected, roles, candidates, quotas, **after_reset).admission,
                         expected.admission)
        quotas["shared"] = replace(quotas["shared"], remaining=4)
        result = revalidate(expected, roles, candidates, quotas, **after_reset)
        self.assertFalse(result.admission)
        self.assertIn("new preview", result.refusal)

    def test_multiple_windows_all_constrain_capacity(self):
        top = replace(self.top, demand=(("shared", 3), ("weekly", 3)))
        quotas = {"shared": self.quota, "weekly": replace(self.quota, remaining=6),
                  "separate": self.quota}
        result = preview([self.build], [top, self.alt], quotas, **self.inputs)
        self.assertEqual(result.admission, (("build", self.alt),))
        self.assertIn("weekly", result.skipped[0].reason)

    def test_whole_team_minimizes_worst_rank_before_role_priority(self):
        x = candidate("m1", "x", "shared")
        y = candidate("m2", "y", "shared")
        z = candidate("m3", "z", "shared")
        roles = [
            Role("build", ("m1", "m2")),
            Role("review", ("m1", "n1", "n2", "n3", "n4", "m3")),
        ]
        quotas = {"shared": replace(self.quota, remaining=30)}
        result = preview(roles, [x, y, z], quotas, **self.inputs)
        self.assertEqual(result.admission, (("build", y), ("review", x)))
        self.assertIn("lower worst-rank team exists", [skip.reason for skip in result.skipped])
        self.assertEqual(result, preview(reversed(roles), [z, y, x], quotas, **self.inputs))

    def test_total_rank_decides_when_worst_rank_ties(self):
        x = candidate("m1", "x", "shared")
        y = candidate("m2", "y", "shared")
        z = candidate("m3", "z", "shared")
        fixed = replace(candidate("fixed", "fixed", "shared"),
                        authorized_roles=frozenset({"document"}))
        roles = [
            Role("build", ("m1", "m2")),
            Role("review", ("m1", "n1", "n2", "m3")),
            Role("document", ("n1", "n2", "n3", "fixed")),
        ]
        result = preview(roles, [x, y, z, fixed],
                         {"shared": replace(self.quota, remaining=30)}, **self.inputs)
        self.assertEqual(result.admission, (("build", y), ("document", fixed), ("review", x)))
        self.assertIn("lower total-rank team exists", [skip.reason for skip in result.skipped])

    def test_equal_rank_uses_minimum_pool_headroom_in_jobs(self):
        tight = candidate("top", "a", "tight")
        roomy = candidate("top", "z", "roomy")
        reviewer = candidate("reviewer", "r", "review")
        quotas = {
            "tight": replace(self.quota, remaining=19, job_cost=6),
            "roomy": replace(self.quota, remaining=13, job_cost=2),
            "review": replace(self.quota, remaining=19, job_cost=3),
        }
        result = preview([self.build, Role("review", ("reviewer",))],
                         [tight, roomy, reviewer], quotas, **self.inputs)
        self.assertEqual(result.admission, (("build", roomy), ("review", reviewer)))
        self.assertIn("team with more minimum quota headroom exists",
                      [skip.reason for skip in result.skipped])

    def test_launcher_group_counts_distinct_seats_together(self):
        first = replace(candidate("top", "a", "shared"), group="single")
        second = replace(candidate("reviewer", "b", "shared"), group="single")
        third = replace(second, slot="c")
        alternate = replace(candidate("backup", "d", "other"), group="other")
        roles = [self.build, Role("review", ("reviewer", "backup"))]
        quotas = {"shared": replace(self.quota, remaining=30), "other": self.quota}
        inputs = {**self.inputs, "max_concurrent": {"single": 1, "other": 1}}
        result = preview(roles, [first, second, third, alternate], quotas, **inputs)
        self.assertEqual(result.admission, (("build", first), ("review", alternate)))
        self.assertIn("launcher group single at max_concurrent",
                      [skip.reason for skip in result.skipped])
        refusal = preview(roles, [first, second, third], quotas, **inputs)
        self.assertEqual(refusal.refusal, "no feasible whole team")
        self.assertFalse(refusal.admission)

    def test_missing_or_invalid_launcher_limit_refuses(self):
        top = replace(self.top, group="single")
        for limits in ({}, {"single": 0}, {"single": True}):
            with self.subTest(limits=limits):
                result = preview([self.build], [top], {"shared": self.quota},
                                 **{**self.inputs, "max_concurrent": limits})
                self.assertIn("max_concurrent", result.refusal)
                self.assertFalse(result.admission)

    def test_dispatch_rechecks_age_before_reset(self):
        quotas = {"shared": replace(self.quota, resets_at=200)}
        expected = preview([self.build], [self.top], quotas, **self.inputs)
        result = revalidate(expected, [self.build], [self.top], quotas,
                            **{**self.inputs, "now": 106})
        self.assertIn("stale", result.refusal)
        self.assertFalse(result.admission)

    def test_duplicate_ranked_models_refuse_by_role_name(self):
        role = replace(self.build, preferred_models=("top", "alternate", "top"))
        result = preview([role], [self.top, self.alt],
                         {"shared": self.quota, "separate": self.quota}, **self.inputs)
        self.assertEqual(result.refusal, "duplicate preferred model for role build")
        self.assertFalse(result.admission)

    def test_unranked_pin_does_not_mask_worst_rank_of_other_roles(self):
        roles = [
            Role("build", ("b0", "b1", "b2")),
            Role("review", ("r0", "r1", "r2", "r3")),
            Role("document", ("d0", "d1", "d2", "d3", "d4"), model="unranked_doc"),
        ]
        b0 = candidate("b0", "contended", "pool")
        b2 = candidate("b2", "build", "pool")
        r2 = candidate("r2", "contended", "pool")
        r3 = candidate("r3", "review", "pool")
        pinned = replace(candidate("unranked_doc", "doc", "pool"),
                         authorized_roles=frozenset({"document"}))
        result = preview(roles, [b0, b2, r2, r3, pinned],
                         {"pool": replace(self.quota, remaining=30)}, **self.inputs)
        self.assertEqual(dict(result.admission), {"build": b2, "review": r2, "document": pinned})

    def test_no_feasible_team_explains_each_eligible_candidate(self):
        build = replace(self.top, demand=(("shared", 5),))
        review = replace(candidate("reviewer", "r", "shared"), model_family=build.model_family)
        other_seat = replace(review, slot="r2")
        reviewer = Role("review", ("reviewer",))
        full = {"shared": replace(self.quota, remaining=30)}
        empty = {"shared": replace(self.quota, remaining=0)}
        cases = [
            ([self.build], [build], empty, {}, "insufficient quota"),
            ([self.build, reviewer], [build, review], full,
             {"distinct_models": (("build", "review"),)}, "cross-model review"),
            ([self.build, reviewer],
             [replace(entry, group="single") for entry in (build, review, other_seat)],
             full, {"max_concurrent": {"single": 1}}, "max_concurrent"),
        ]
        for roles, entries, quotas, extra, explanation in cases:
            with self.subTest(explanation=explanation):
                result = preview(roles, entries, quotas, **{**self.inputs, **extra})
                self.assertEqual(result.refusal, "no feasible whole team")
                self.assertEqual({skip.candidate for skip in result.skipped}, set(entries))
                self.assertTrue(any(explanation in skip.reason for skip in result.skipped))

    def test_pass_over_explains_standalone_quota_before_slot_conflict(self):
        high = replace(self.top, slot="r", demand=(("empty", 5),))
        reviewer = candidate("reviewer", "r", "shared")
        quotas = {"empty": replace(self.quota, remaining=0),
                  "shared": self.quota, "separate": self.quota}
        result = preview([self.build, Role("review", ("reviewer",))],
                         [high, self.alt, reviewer], quotas, **self.inputs)
        self.assertEqual(dict(result.admission)["build"], self.alt)
        self.assertEqual(next(skip.reason for skip in result.skipped
                              if skip.role == "build" and skip.candidate == high),
                         "insufficient quota after reserves in empty")

    def test_wrong_typed_fields_refuse_in_preview_and_dispatch(self):
        roles = [self.build]
        quotas = {"shared": self.quota}
        expected = preview(roles, [self.top], quotas, **self.inputs)
        for field, value in (("observed_at", None), ("resets_at", True), ("ok", "false")):
            with self.subTest(field=field):
                invalid = {"shared": replace(self.quota, **{field: value})}
                self.assertIn("shared", preview(roles, [self.top], invalid, **self.inputs).refusal)
                dispatch = revalidate(expected, roles, [self.top], invalid, **self.inputs)
                self.assertIn("shared", dispatch.refusal)
        for field, value in (("now", None), ("max_age", True)):
            with self.subTest(field=field):
                inputs = {**self.inputs, field: value}
                self.assertIn("freshness", preview(roles, [self.top], quotas, **inputs).refusal)
                self.assertIn("freshness", revalidate(expected, roles, [self.top], quotas,
                                                      **inputs).refusal)
        malformed = [replace(self.top, available="false")]
        self.assertIn("slot b", preview(roles, malformed, quotas, **self.inputs).refusal)
        self.assertIn("slot b", revalidate(expected, roles, malformed, quotas,
                                           **self.inputs).refusal)

    def test_subscription_route_forms_and_case_insensitive_review_identity(self):
        qualified = replace(self.top, route="subscription:codex", model_family="Model")
        roles = [self.build, Role("review", ("reviewer",))]
        lower = replace(candidate("reviewer", "review", "shared"), model_family="model")
        quotas = {"shared": replace(self.quota, remaining=30), "separate": self.quota}
        inputs = {**self.inputs, "distinct_models": (("build", "review"),)}
        result = preview(roles, [qualified, self.alt, lower], quotas, **inputs)
        self.assertEqual(dict(result.admission)["build"], self.alt)
        valid = replace(lower, model_family="different")
        result = preview(roles, [qualified, self.alt, valid], quotas, **inputs)
        self.assertEqual(dict(result.admission)["build"], qualified)
        for placeholder in ("UNKNOWN", "auto", "default", "unspecified", "none", "n-a"):
            with self.subTest(placeholder=placeholder):
                unknown = replace(lower, model_family=placeholder)
                result = preview(roles, [qualified, unknown], quotas, **inputs)
                self.assertFalse(result.admission)
                self.assertIn("model identity unknown for cross-model review",
                              [skip.reason for skip in result.skipped])
        for route in ("subscription:", "subscription: ", "api:codex", "openrouter"):
            with self.subTest(route=route):
                result = preview([self.build], [replace(qualified, route=route)],
                                 quotas, **self.inputs)
                self.assertFalse(result.admission)

    def test_malformed_routes_and_families_cannot_authorize_a_team(self):
        roles = [self.build, Role("review", ("reviewer",))]
        reviewer = candidate("reviewer", "r", "separate")
        quotas = {"shared": self.quota, "separate": self.quota}
        inputs = {**self.inputs, "distinct_models": (("build", "review"),)}
        expected = preview(roles, [self.top, reviewer], quotas, **inputs)
        self.assertTrue(expected.admission)
        for field, values in (
            ("route", (None, 1, "subscription: a", "subscription:a b", "subscription:a\n", "subscription:a\x00")),
            ("model_family", (None, 1, " ", " unknown ", " top ", "top\n", "t\x00op")),
        ):
            for value in values:
                with self.subTest(field=field, value=value):
                    team = [self.top, replace(reviewer, **{field: value})]
                    self.assertFalse(preview(roles, team, quotas, **inputs).admission)
                    self.assertFalse(revalidate(expected, roles, team, quotas, **inputs).admission)
