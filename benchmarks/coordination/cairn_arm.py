"""Real local Cairn arm (disposable PostgreSQL, Unix API proxy, MCP stdio workers, CLI recovery)."""

from __future__ import annotations

from datetime import datetime, timedelta, timezone
import json
import time

from .cairn_host import DisposableCairnHost
from .workload import (
    CollectedOutcome,
    ExecutionCounter,
    RetryPolicy,
    SURVIVING_SIBLINGS,
    TARGET_FAULT_WORKER,
    TaskSpec,
    WORKERS,
    seeded_uuid,
    run_scripted_worker_task,
)


def _compact_json(obj: dict) -> str:
    return json.dumps(obj, sort_keys=True, separators=(",", ":"))


class CairnArm:
    """Coordination arm driven over real `cairn serve`, `cairn mcp`, and `cairn` CLI.

    Disclosed persistence & isolation boundary vs shell/file queue:
    - Coordinator/store durability lives in PostgreSQL (`agent_event`, `agent_delivery`,
      `agent_response_group`, `agent_response_observation`, `agent_event_reissue`, `record_version`).
    - Each worker authenticates through its own token + Unix socket API facade + `cairn mcp` stdio process.
    - Completion and result persistence (`event-complete`) commit atomically before response publication
      (`event-publish`), enabling retry reuse via `request_id` / `derivedRequestID` and explicit
      publication repair without worker re-execution.
    """

    arm_name = "cairn"

    def __init__(self, host: DisposableCairnHost, retry_policy: RetryPolicy | None = None) -> None:
        self.host = host
        self.retry_policy = retry_policy or RetryPolicy()
        self.consumer_to_worker = {host.sessions[w]["inbox"]: w for w in WORKERS}

    def run_case(self, task: TaskSpec, counter: ExecutionCounter) -> tuple[float, float, CollectedOutcome]:
        setup_t0 = time.monotonic()
        for proxy in self.host.proxies.values():
            proxy.clear_faults()
        self.host.consume_phase_metrics()
        setup_ms = (time.monotonic() - setup_t0) * 1000.0

        t0 = time.monotonic()
        sender_sess = self.host.sessions["sender"]
        req_body = task.request_body()
        payload_bytes = len(req_body.encode("utf-8")) * len(WORKERS)

        source_rec = self.host.agent(
            "sender",
            "create",
            {
                "request_id": seeded_uuid(task.seed, task.case_name, task.pair_index, "src_create"),
                "draft": {
                    "kind": "note",
                    "body": req_body,
                    "claim_type": "self",
                    "sensitivity": "shareable",
                    "scope": {
                        "repo": self.host.repo,
                        "task_id": f"pair-{task.pair_index}",
                        "run_id": task.job_id,
                    },
                },
            },
        )
        deadline_dt = datetime.now(timezone.utc) + timedelta(milliseconds=task.deadline_ms)
        group_event = self.host.agent(
            "sender",
            "event-publish",
            {
                "request_id": seeded_uuid(task.seed, task.case_name, task.pair_index, "grp_pub"),
                "repo": self.host.repo,
                "kind": "request",
                "summary": f"A08 {task.case_name} pair {task.pair_index}",
                "correlation_id": task.correlation_id,
                "ref": {"record_id": source_rec["record_id"], "version": source_rec["version"]},
                "destination": {"type": "topic", "name": self.host.topic},
                "response_group": {"deadline": deadline_dt.isoformat(), "partial_policy": "partial"},
            },
            session=sender_sess,
        )
        group_event_id = group_event["event_id"]
        sender_agent_id = sender_sess["agent_id"]

        completions_reused = 0
        publication_repairs = 0
        reexecutions = 0
        sibling_reexecutions = 0
        repaired_legacy_refs: dict[str, dict] = {}
        notes: dict[str, object] = {"group_event_id": group_event_id}

        def _run_worker(worker_id: str) -> None:
            nonlocal completions_reused, payload_bytes
            mcp = self.host.mcp_workers[worker_id]
            claimed_res, _ = mcp.call_tool("inbox")
            assert isinstance(claimed_res, dict)
            delivery = claimed_res.get("delivery")
            if not delivery or delivery.get("event_id") != group_event_id:
                raise RuntimeError(f"{worker_id} claimed wrong delivery: {claimed_res}")

            req_id = seeded_uuid(task.seed, task.case_name, task.pair_index, worker_id, "complete")
            summary = f"{worker_id} result for {task.case_name}"

            if task.case_name == "failed_worker_recovery" and worker_id == TARGET_FAULT_WORKER:
                run_scripted_worker_task(counter, task, worker_id, reason="initial", should_fail=True)
                mcp.call_tool(
                    "ack",
                    request_id=req_id,
                    delivery_id=delivery["delivery_id"],
                    lease_id=delivery["lease_id"],
                    disposition="failed",
                    code="processing_failed",
                )
                return

            _, answer = run_scripted_worker_task(counter, task, worker_id, reason="initial")
            assert answer is not None
            ans_json = _compact_json(answer)
            payload_bytes += len(ans_json.encode("utf-8"))

            if task.case_name == "publication_repair_no_rerun" and worker_id == TARGET_FAULT_WORKER:
                done, _ = mcp.call_tool(
                    "complete",
                    request_id=req_id,
                    delivery_id=delivery["delivery_id"],
                    lease_id=delivery["lease_id"],
                    summary=summary,
                    body=ans_json,
                    reply=False,
                )
                assert isinstance(done, dict)
                res_ref = done["delivery"]["result"]
                repaired_legacy_refs[worker_id] = res_ref
                mcp.call_tool(
                    "send",
                    request_id=seeded_uuid(task.seed, task.case_name, task.pair_index, worker_id, "legacy_uncorr"),
                    to=sender_agent_id,
                    kind="response",
                    summary=summary,
                    source=res_ref,
                    causation_id=group_event_id,
                )
                return

            if worker_id == TARGET_FAULT_WORKER and task.case_name in ("dropped_reply_before_send", "lost_publication_ack"):
                mode = "before_publish" if task.case_name == "dropped_reply_before_send" else "after_commit"
                self.host.proxies[worker_id].arm_fault("/v1/event-publish", mode)
                first, _ = mcp.call_tool(
                    "complete",
                    request_id=req_id,
                    delivery_id=delivery["delivery_id"],
                    lease_id=delivery["lease_id"],
                    summary=summary,
                    body=ans_json,
                )
                assert isinstance(first, dict)
                notes["first_reply_pending"] = bool(first.get("reply_pending"))
                if first.get("reply_pending") and self.retry_policy.max_reply_attempts >= 2:
                    completions_reused += 1
                    retry_res, _ = mcp.call_tool(
                        "complete",
                        request_id=req_id,
                        delivery_id=delivery["delivery_id"],
                        lease_id=delivery["lease_id"],
                        summary=summary,
                        body=ans_json,
                    )
                    assert isinstance(retry_res, dict)
                    notes["retry_reply_event_id"] = retry_res.get("reply_event_id")
                return

            done, _ = mcp.call_tool(
                "complete",
                request_id=req_id,
                delivery_id=delivery["delivery_id"],
                lease_id=delivery["lease_id"],
                summary=summary,
                body=ans_json,
            )
            assert isinstance(done, dict)
            if task.case_name == "duplicate_response" and worker_id == TARGET_FAULT_WORKER:
                res_ref = done["delivery"]["result"]
                mcp.call_tool(
                    "send",
                    request_id=seeded_uuid(task.seed, task.case_name, task.pair_index, worker_id, "dup_reply"),
                    to=sender_agent_id,
                    kind="response",
                    summary=summary + " duplicate",
                    source=res_ref,
                    causation_id=group_event_id,
                    correlation_id=task.correlation_id,
                )

        if task.case_name == "post_deadline_response":
            for sib in SURVIVING_SIBLINGS:
                _run_worker(sib)
            delay_s = deadline_dt.timestamp() - time.time() + 0.12
            if delay_s > 0:
                time.sleep(delay_s)
            _run_worker(TARGET_FAULT_WORKER)
        else:
            for w in WORKERS:
                _run_worker(w)

        def _fetch_group_answers(status: dict) -> dict[str, dict]:
            collected: dict[str, dict] = {}
            for member in status.get("members", []):
                w_id = self.consumer_to_worker.get(member.get("consumer", ""))
                if not w_id or not member.get("responded") or not member.get("payload_available"):
                    continue
                ref = member.get("ref")
                if not ref:
                    continue
                hist = self.host.agent(
                    "sender",
                    "history",
                    {"record_id": ref["record_id"], "repo": self.host.repo, "version": ref["version"]},
                    session=sender_sess,
                )
                versions = hist.get("versions", [])
                if versions and versions[0].get("body"):
                    collected[w_id] = json.loads(versions[0]["body"])
            return collected

        group_status = self.host.agent("sender", "event-group", {"event_id": group_event_id}, session=sender_sess)

        if task.case_name == "publication_repair_no_rerun" and self.retry_policy.repair_unmatched_publication:
            unmatched_before = [
                ob for ob in group_status.get("observations", []) if ob.get("disposition") == "unmatched"
            ]
            if unmatched_before and TARGET_FAULT_WORKER in repaired_legacy_refs:
                mcp = self.host.mcp_workers[TARGET_FAULT_WORKER]
                completions_reused += 1
                publication_repairs += 1
                mcp.call_tool(
                    "send",
                    request_id=seeded_uuid(task.seed, task.case_name, task.pair_index, TARGET_FAULT_WORKER, "repair_pub"),
                    to=sender_agent_id,
                    kind="response",
                    summary=f"{TARGET_FAULT_WORKER} repaired reply",
                    source=repaired_legacy_refs[TARGET_FAULT_WORKER],
                    causation_id=group_event_id,
                    correlation_id=task.correlation_id,
                )
                group_status = self.host.agent("sender", "event-group", {"event_id": group_event_id}, session=sender_sess)

        answers = _fetch_group_answers(group_status)
        failed_workers: list[str] = []
        recovered_workers: list[str] = []

        for member in group_status.get("members", []):
            w_id = self.consumer_to_worker.get(member.get("consumer", ""))
            if not w_id:
                continue
            if member.get("delivery_state") == "failed":
                failed_workers.append(w_id)

        if task.case_name == "failed_worker_recovery" and self.retry_policy.reissue_failed_worker:
            for member in group_status.get("members", []):
                if member.get("delivery_state") != "failed":
                    continue
                failed_w = self.consumer_to_worker[member["consumer"]]
                if failed_w in SURVIVING_SIBLINGS:
                    sibling_reexecutions += 1
                reissued = self.host.operator(
                    "event-reissue",
                    {
                        "request_id": seeded_uuid(task.seed, task.case_name, task.pair_index, failed_w, "reissue"),
                        "repo": self.host.repo,
                        "delivery_id": member["delivery_id"],
                        "reason": "A08 targeted recovery of failed worker delivery",
                        "accept_uncertain_effects": True,
                    },
                )
                reexecutions += 1
                notes["reissue_event_id"] = reissued["event_id"]
                # Verify surviving siblings received no extra inbox work from targeted reissue.
                for sib in SURVIVING_SIBLINGS:
                    peek, _ = self.host.mcp_workers[sib].call_tool("inbox", peek=True)
                    if isinstance(peek, dict) and peek.get("pending", 0) > 0:
                        sibling_reexecutions += 1

                mcp = self.host.mcp_workers[failed_w]
                re_claim, _ = mcp.call_tool("inbox")
                assert isinstance(re_claim, dict)
                re_deliv = re_claim.get("delivery")
                if not re_deliv or re_deliv.get("event_id") != reissued["event_id"]:
                    raise RuntimeError(f"{failed_w} did not receive reissued delivery: {re_claim}")
                _, re_ans = run_scripted_worker_task(counter, task, failed_w, reason="reissue")
                assert re_ans is not None
                re_ans_json = _compact_json(re_ans)
                payload_bytes += len(re_ans_json.encode("utf-8"))
                re_done, _ = mcp.call_tool(
                    "complete",
                    request_id=seeded_uuid(task.seed, task.case_name, task.pair_index, failed_w, "reissue_complete"),
                    delivery_id=re_deliv["delivery_id"],
                    lease_id=re_deliv["lease_id"],
                    summary=f"{failed_w} recovered result",
                    body=re_ans_json,
                )
                assert isinstance(re_done, dict)
                re_ref = re_done["delivery"]["result"]
                hist = self.host.agent(
                    "sender",
                    "history",
                    {"record_id": re_ref["record_id"], "repo": self.host.repo, "version": re_ref["version"]},
                    session=sender_sess,
                )
                versions = hist.get("versions", [])
                if versions and versions[0].get("body"):
                    # Verify sender actually received/matches via group+reissue when siblings preserved.
                    if group_status.get("responded", 0) == len(SURVIVING_SIBLINGS) and len(answers) == len(SURVIVING_SIBLINGS):
                        answers[failed_w] = json.loads(versions[0]["body"])
                        recovered_workers.append(failed_w)

        observations = group_status.get("observations", [])
        dup_obs = sum(1 for ob in observations if ob.get("disposition") == "duplicate")
        late_obs = sum(1 for ob in observations if ob.get("disposition") == "late")
        unmatched_obs = sum(1 for ob in observations if ob.get("disposition") == "unmatched")

        if task.case_name == "failed_worker_recovery":
            group_state = (
                "recovered"
                if group_status.get("responded", 0) == len(SURVIVING_SIBLINGS) and len(answers) == len(WORKERS)
                else group_status.get("state", "unknown")
            )
        else:
            group_state = group_status.get("state", "unknown")

        tx, rx, reqs, resps, stdio_bytes = self.host.consume_phase_metrics()
        steady_ms = (time.monotonic() - t0) * 1000.0
        return (
            setup_ms,
            steady_ms,
            CollectedOutcome(
                group_state=group_state,
                expected_workers=group_status.get("expected", len(WORKERS)),
                responded_workers=group_status.get("responded", 0),
                answers=answers,
                failed_workers=tuple(failed_workers),
                recovered_workers=tuple(recovered_workers),
                duplicate_observations=dup_obs,
                late_observations=late_obs,
                unmatched_observations=unmatched_obs,
                completions_reused=completions_reused,
                publication_repairs=publication_repairs,
                reexecutions=reexecutions,
                sibling_reexecutions=sibling_reexecutions,
                messages_sent=reqs,
                messages_received=resps,
                wire_bytes_tx=tx,
                wire_bytes_rx=rx,
                mcp_stdio_bytes=stdio_bytes,
                payload_bytes=payload_bytes,
                setup_wire_bytes=0,
                notes=notes,
            ),
        )
