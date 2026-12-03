#!/usr/bin/env python3
"""Exercise a real compact notice batch through a disposable Cairn API.

This invokes the native coordinator helper in a synthetic owner process. It
proves per-item Store transitions, not a provider/model turn or task outcome.
"""

import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import time
import uuid

import coordination_config
import disposable_host

from native_notice_batch_diagnostics import AdvanceDiagnosticWriter


def require(value, message):
    if not value:
        raise AssertionError(message)


def call(binary, home, env, role, operation, body):
    socket_path = disposable_host.short_socket_path(home / "api.sock", label="native_notice_batch")
    return disposable_host.run_envelope(
        [binary, "agent", "--socket", socket_path, "--token-file", home / f"{role}.token",
         operation], body, env=env, timeout=15, label=operation)


def operator(binary, env, operation, body=None, args=()):
    return disposable_host.run_envelope([binary, operation, *args], body, env=env, timeout=15,
                                        stdout_limit=100_000, label="operator " + operation)


def compact(script, root, env, native_session_id, operation, handle, disposition=None, code=None,
            diagnostic_writer=None):
    command = [str(script), "coordination", "inbox", "compact", operation, handle]
    if disposition:
        command.append(disposition)
    if code:
        command += ["--code", code]
    # The helper is a child of this synthetic native owner, not the outer
    # Codex session running the test harness.
    helper_env = dict(env, CAIRN_INBOX_ROOT=str(root))
    helper_env.pop("CLAUDE_SESSION_ID", None)
    helper_env["CODEX_THREAD_ID"] = native_session_id
    result = subprocess.run(command, env=helper_env,
                            text=True, capture_output=True, timeout=30)
    require(len(result.stdout) < 100_000 and len(result.stderr) < 100_000,
            "compact response too large")
    response = json.loads(result.stdout)
    if operation == "advance":
        if diagnostic_writer is not None:
            diagnostic_writer.record_advance(response, result.returncode)
        # Keep the response contract observable even when a later fixture
        # assertion fails. Never retain handles, source text, IDs, or stderr.
        report_path = root / "advance-shape.json"
        report = json.loads(report_path.read_text()) if report_path.exists() else {
            "schema": "cairn.native-notice-batch-advance-shape/1",
            "responses": []}
        report["responses"].append({
            "keys": sorted(response) if isinstance(response, dict) else [],
            "schema": response.get("schema") if isinstance(response, dict) else None,
            "ok": response.get("ok") if isinstance(response, dict) else None,
            "status": response.get("status") if isinstance(response, dict) else None,
            "next_type": ("null" if response.get("next") is None else
                          "string" if isinstance(response.get("next"), str) else
                          type(response.get("next")).__name__)
                          if isinstance(response, dict) and "next" in response else "absent",
            "remainder": response.get("remainder") if isinstance(response, dict) else None,
            "batch_index": response.get("batch_index") if isinstance(response, dict) else None,
            "batch_limit": response.get("batch_limit") if isinstance(response, dict) else None,
            "returncode": result.returncode,
        })
        report_path.write_text(json.dumps(report, indent=2, sort_keys=True) + "\n")
    require(result.returncode == 0 and response.get("ok") is True,
            f"compact {operation}: {response.get('status')}: {response.get('message')}")
    return response


def sql_count(dsn, table):
    require(table in ("agent_event", "agent_session", "agent_session_attempt"),
            "unsupported disposable count table")
    return int(disposable_host.run_sql(dsn, f"SELECT count(*) FROM cairn.{table}"))


def check(binary, diagnostic_output=None):
    provided = disposable_host.ProvidedCluster.from_environment()
    cluster = provided.root

    repo = "fixture:native-notice-batch"
    host = disposable_host.DisposableHost.start(
        provided, binary=binary, repo=repo, database="cairn_native_notice_batch",
        home=cluster / "native-notice-batch-home", roles=("sender", "worker"),
        principals=lambda role: f"agent/native-batch-{role}-{uuid.uuid4()}")
    home, env, dsn, principals = host.home, host.env, host.dsn, host.principals
    diagnostic_writer = (AdvanceDiagnosticWriter(diagnostic_output, cluster)
                         if diagnostic_output is not None else None)
    try:
        require(sql_count(dsn, "agent_event") == 0 and sql_count(dsn, "agent_session") == 0,
                "notice-batch database is not fresh")
        for role in ("sender", "worker"):
            call(binary, home, env, role, "version", {})
        forget_grant = operator(binary, env, "bootstrap", {
            "request_id": str(uuid.uuid4()),
            "reason": "Authorize forgetting one source in a disposable native batch fixture"})
        session_id = f"synthetic-native-batch-{uuid.uuid4()}"
        registered = call(binary, home, env, "worker", "agent-register", {
            "request_id": str(uuid.uuid4()), "binding": "worker",
            "native_session_id": session_id,
            "metadata": {"harness": "codex", "project": "fixture",
                         "workspace": str(cluster), "state": "idle",
                         "delivery_mode": "existing-session"}})
        session = {key: registered[key] for key in ("agent_id", "execution_id")}
        require(registered["inbox"] == "agent/" + session["agent_id"],
                "registered worker inbox differs")
        events = []
        for index in range(4):
            body = ("Synthetic oversized middle source. " + "qualification " * 2500
                    if index == 1 else f"Synthetic routine notice {index + 1}; exact source.")
            source = call(binary, home, env, "sender", "create", {
                "request_id": str(uuid.uuid4()),
                "draft": {"kind": "note", "body": body,
                          "scope": {"repo": repo, "task_id": "*", "run_id": "*"},
                          "claim_type": "self", "sensitivity": "shareable"}})
            require(source["body"] == body
                    and source["observed_writer"] == principals["sender"],
                    "routine source writer/body differs")
            ref = {"record_id": source["record_id"], "version": source["version"]}
            event_req = {
                "request_id": str(uuid.uuid4()), "kind": "notice", "action": "review", "ref": ref,
                "destination": {"type": "agent", "name": registered["inbox"]},
                "notice_policy": {"version": 1, "urgency": "routine", "defer_seconds": 0}}
            if len(body.encode("utf-8")) > 280:
                event_req["summary"] = "Synthetic oversized middle source"
            event = call(binary, home, env, "sender", "event-publish", event_req)
            require(event["kind"] == "notice" and event["ref"] == ref
                    and event["notice_policy"]["owner"] == principals["sender"],
                    "routine notice policy or ref differs")
            delivery = call(binary, home, env, "sender", "event-inspect",
                            {"event_id": event["event_id"]})["deliveries"]
            require(len(delivery) == 1 and delivery[0]["state"] == "pending"
                    and delivery[0]["consumer"] == registered["inbox"],
                    "routine delivery not pending")
            events.append({"event_id": event["event_id"], "delivery_id": delivery[0]["delivery_id"],
                           "ref": ref, "body": body})
        require(sql_count(dsn, "agent_event") == 4, "expected four waiting notices")

        turn_id = f"synthetic-native-turn-{uuid.uuid4()}"
        claim = {"request_id": str(uuid.uuid4()), "session": session,
                 "delivery_id": events[0]["delivery_id"], "native_turn_id": turn_id,
                 "turn_exclusive": False}
        first = call(binary, home, env, "worker", "session-inbox-claim", claim)["attempt"]
        require(first is not None and first["delivery"]["event"]["event_id"] == events[0]["event_id"],
                "initial native claim differs")
        script = provided.lifecycle_binary()
        root = cluster / "native-notice-batch-coordination"
        state_dir = root / "state" / "worker"
        state_dir.mkdir(parents=True, mode=0o700)
        binding_dir = root / "bindings"
        binding_dir.mkdir(mode=0o700)
        config = {"cairn": str(binary), "socket": str(host.socket),
                  "token_file": str(home / "worker.token"),
                  "state_dir": str(state_dir), "binding": "worker", "harness": "codex",
                  "repo": repo, "native_delivery": True, "process_names": ["python3"],
                  "compact_inbox_version": 1, "notice_batch_version": 1}
        cfg_path = binding_dir / "worker.json"
        coordination_config.write_state(cfg_path, config)
        state_path = coordination_config.state_path(config, session_id)
        state = {"agent": registered, "process": coordination_config.process_reference(os.getpid()),
                 "inbox_intent": {"request_id": first["attempt_id"], "session": session,
                                  "native_turn_id": turn_id}, "inbox_attempt": first}
        coordination_config.write_state(state_path, state)
        wake = coordination_config.wake_message({"session": session, "delivery_id": events[0]["delivery_id"]})
        hook_ev = {"session_id": session_id, "turn_id": turn_id, "cwd": str(cluster),
                   "hook_event_name": "UserPromptSubmit", "prompt": wake}
        hook_res = subprocess.run([str(script), "coordination", "hook", "--config", str(cfg_path)],
                                  input=json.dumps(hook_ev), text=True, capture_output=True, env=env, timeout=15)
        require(hook_res.returncode == 0, f"initial Go hook failed: {hook_res.stderr}")
        cue = json.loads(hook_res.stdout).get("hookSpecificOutput", {}).get("additionalContext", "")
        require("cairn-inbox" in cue and events[0]["body"] in cue,
                "first compact notice did not expose exact short source")
        attempts = []
        leases = set()
        handles = set()
        for index, (disposition, code) in enumerate((("handled", None),
                                                      ("failed", "source_unavailable"),
                                                      ("ignored", "unsupported_kind"))):
            current = json.loads(state_path.read_text())["inbox_attempt"]
            context_path = state_dir / "inbox" / (current["attempt_id"] + ".json")
            context = json.loads(context_path.read_text())
            handle = context["compact_handle"]
            require(handle not in handles and current["delivery"]["delivery_id"] == events[index]["delivery_id"]
                    and current["delivery"]["event"]["ref"] == events[index]["ref"]
                    and current["native_turn_id"] == turn_id
                    and (current.get("batch_index") or 1) == index + 1
                    and (current.get("batch_root") or first["attempt_id"]) == first["attempt_id"],
                    "batch item changed turn/root/index/source")
            require(current["delivery"]["lease_id"] not in leases,
                    "two batch items shared a lease")
            handles.add(handle)
            leases.add(current["delivery"]["lease_id"])
            if index == 1:
                # The second delivery is admitted with its own lease before
                # this authorized source removal. Its compact context is
                # oversized, so the cue contains only the scoped handle.
                require(events[index]["body"] not in handoff["next"],
                        "oversized forgotten source leaked into the next cue")
                preview = operator(binary, env, "preview-delete",
                                   args=(events[index]["ref"]["record_id"],))
                forgotten = operator(binary, env, "forget", {
                    "request_id": str(uuid.uuid4()),
                    "record_id": events[index]["ref"]["record_id"],
                    "expected_version": events[index]["ref"]["version"],
                    "grant_id": forget_grant["grant_id"],
                    "preview_id": preview["preview_id"]})
                require(forgotten["record_id"] == events[index]["ref"]["record_id"],
                        "operator forgot a different batch source")
                read_env = dict(env, CAIRN_INBOX_ROOT=str(root), CODEX_THREAD_ID=session_id)
                read_env.pop("CLAUDE_SESSION_ID", None)
                unavailable = subprocess.run(
                    [str(script), "coordination", "inbox", "compact", "read", handle],
                    env=read_env, text=True, capture_output=True, timeout=30)
                response = json.loads(unavailable.stdout)
                require(unavailable.returncode != 0
                        and response.get("status") == "PAYLOAD_UNAVAILABLE"
                        and events[index]["body"] not in unavailable.stdout
                        and events[index]["body"] not in unavailable.stderr,
                        "forgotten source did not remain private and explicitly unavailable")
            else:
                exact = compact(script, root, env, session_id, "read", handle)
                require(exact["body"] == events[index]["body"]
                        and exact["source"] == events[index]["ref"],
                        "scoped helper read changed exact source")
            settled = compact(script, root, env, session_id, "settle", handle, disposition, code)
            require(settled["status"] == disposition and settled["attempts"] == 1,
                    "per-item settlement not confirmed")
            attempts.append(current)
            handoff = compact(script, root, env, session_id, "advance", handle,
                              diagnostic_writer=diagnostic_writer)
            if index < 2:
                require(handoff["batch_index"] == index + 2 and handoff["batch_limit"] == 3
                        and isinstance(handoff["next"], str),
                        "next notice was not transferred under batch cap")
                next_attempt = json.loads(state_path.read_text())["inbox_attempt"]
                replay = call(binary, home, env, "worker", "session-inbox-advance", {
                    "request_id": context["batch_advance_request_id"], "session": session,
                    "attempt_id": current["attempt_id"], "version": 1})
                require(replay["attempt"]["attempt_id"] == next_attempt["attempt_id"]
                        and replay["attempt"]["delivery"]["delivery_id"]
                        == events[index + 1]["delivery_id"],
                        "same handoff request produced duplicate or different successor")
            else:
                require(handoff["next"] is None and handoff["remainder"] == "batch_limit",
                        "third item failed to enforce batch cap")
        require(sql_count(dsn, "agent_session_attempt") == 3,
                "handoff retry created duplicate attempts")
        expected_codes = (None, "source_unavailable", "unsupported_kind")
        for index, disposition in enumerate(("handled", "failed", "ignored")):
            expected_code = expected_codes[index]
            delivery = call(binary, home, env, "sender", "event-inspect",
                            {"event_id": events[index]["event_id"]})["deliveries"][0]
            require(delivery["delivery_id"] == events[index]["delivery_id"]
                    and delivery["state"] == disposition and delivery["attempts"] == 1
                    and (delivery.get("code") == expected_code if expected_code
                         else delivery.get("code") is None)
                    and delivery.get("result") is None,
                    "per-item durable delivery outcome differs")
        fourth = call(binary, home, env, "sender", "event-inspect",
                      {"event_id": events[3]["event_id"]})["deliveries"][0]
        require(fourth["state"] == "pending" and fourth["attempts"] == 0,
                "fourth notice was consumed by bounded batch")
        final_attempt = attempts[-1]
        closed = call(binary, home, env, "worker", "session-inbox-reconcile", {
            "request_id": str(uuid.uuid4()), "session": session,
            "attempt_id": final_attempt["attempt_id"], "reason": "delivery_completed"})
        require(closed["finished_at"] is not None,
                "final native hold not reconciled")
        cur_agent = json.loads(state_path.read_text())["agent"]
        registered = call(binary, home, env, "worker", "agent-context", {
            "request_id": str(uuid.uuid4()), "session": session,
            "expected_revision": cur_agent["context_revision"],
            "metadata": dict(cur_agent["metadata"], state="idle")})
        ready = call(binary, home, env, "worker", "session-inbox-ready", session)
        require(ready["delivery_id"] == events[3]["delivery_id"],
                "fourth notice not available for later turn")

        # A priority delivery can arrive after a later turn has claimed its
        # first routine notice. The batch must stop before transferring the
        # already-waiting routine neighbor; neither pending delivery is settled.
        later_source = call(binary, home, env, "sender", "create", {
            "request_id": str(uuid.uuid4()),
            "draft": {"kind": "note", "body": "Synthetic mid-batch priority fixture source.",
                      "scope": {"repo": repo, "task_id": "*", "run_id": "*"},
                      "claim_type": "self", "sensitivity": "shareable"}})
        later_ref = {"record_id": later_source["record_id"], "version": later_source["version"]}
        routine_event = call(binary, home, env, "sender", "event-publish", {
            "request_id": str(uuid.uuid4()), "kind": "notice", "action": "review", "ref": later_ref,
            "destination": {"type": "agent", "name": registered["inbox"]},
            "notice_policy": {"version": 1, "urgency": "routine", "defer_seconds": 0}})
        next_turn = f"synthetic-native-priority-turn-{uuid.uuid4()}"
        priority_claim = {"request_id": str(uuid.uuid4()), "session": session,
                          "delivery_id": ready["delivery_id"], "native_turn_id": next_turn,
                          "turn_exclusive": False}
        first_priority_batch = call(binary, home, env, "worker", "session-inbox-claim", {
            **priority_claim})["attempt"]
        require(first_priority_batch is not None
                and first_priority_batch["delivery"]["event"]["event_id"] == events[3]["event_id"],
                "later turn did not claim the exact remaining routine notice")
        urgent_event = call(binary, home, env, "sender", "event-publish", {
            "request_id": str(uuid.uuid4()), "kind": "notice", "action": "review", "ref": later_ref,
            "destination": {"type": "agent", "name": registered["inbox"]},
            "notice_policy": {"version": 1, "urgency": "urgent", "defer_seconds": 0}})
        priority_state = {"agent": registered, "process": coordination_config.process_reference(os.getpid()),
                          "inbox_intent": {"request_id": first_priority_batch["attempt_id"],
                                           "session": session, "native_turn_id": next_turn},
                          "inbox_attempt": first_priority_batch,
                          "inbox_journals": [first_priority_batch["attempt_id"]],
                          "inbox_result_policy": {"claim_request_id": first_priority_batch["attempt_id"],
                                                   "version": 1}}
        coordination_config.write_state(state_path, priority_state)
        p_wake = coordination_config.wake_message({"session": session, "delivery_id": first_priority_batch["delivery"]["delivery_id"]})
        p_ev = {"session_id": session_id, "turn_id": next_turn, "cwd": str(cluster),
                "hook_event_name": "UserPromptSubmit", "prompt": p_wake}
        p_res = subprocess.run([str(script), "coordination", "hook", "--config", str(cfg_path)],
                               input=json.dumps(p_ev), text=True, capture_output=True, env=env, timeout=15)
        require(p_res.returncode == 0, f"priority Go hook failed: {p_res.stderr}")
        priority_cue = json.loads(p_res.stdout).get("hookSpecificOutput", {}).get("additionalContext", "")
        require("cairn-inbox" in priority_cue, "new routine item did not receive its own compact context")
        priority_context = json.loads((state_dir / "inbox" /
                                       (first_priority_batch["attempt_id"] + ".json")).read_text())
        priority_handle = priority_context["compact_handle"]
        settled_priority = compact(script, root, env, session_id, "settle", priority_handle, "handled")
        require(settled_priority["status"] == "handled" and settled_priority["attempts"] == 1,
                "claimed routine item was not explicitly settled")
        stopped = compact(script, root, env, session_id, "advance", priority_handle,
                          diagnostic_writer=diagnostic_writer)
        require(stopped["next"] is None and stopped["remainder"] == "priority_waiting",
                "urgent arrival failed to stop the native batch")
        for event in (routine_event, urgent_event):
            delivery = call(binary, home, env, "sender", "event-inspect",
                            {"event_id": event["event_id"]})["deliveries"][0]
            require(delivery["state"] == "pending" and delivery["attempts"] == 0,
                    "batch stop settled or claimed a neighboring delivery")
        reconciled = call(binary, home, env, "worker", "session-inbox-reconcile", {
            "request_id": str(uuid.uuid4()), "session": session,
            "attempt_id": first_priority_batch["attempt_id"], "reason": "delivery_completed"})
        require(reconciled["finished_at"] is not None,
                "priority boundary did not retain explicit turn settlement")
        print(json.dumps({"case": "native_notice_batch", "store_api": "disposable",
                          "source_helper": "real", "items_in_one_synthetic_turn": 3,
                          "outcomes": ["handled", "failed", "ignored"],
                          "forgotten_middle_source": "explicit_source_unavailable_neighbors_preserved",
                          "remainder": "batch_limit_fourth_pending",
                          "urgent_arrival": "stops_batch_without_claiming_neighbor",
                          "handoff_retry": "same_attempt_no_duplicate",
                          "provider_called": False, "task_outcome": "unassessed"}))
    finally:
        host.close()
        if diagnostic_writer is not None:
            diagnostic_writer.close()


if __name__ == "__main__":
    import argparse
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("--diagnostic-output", type=Path,
                        help="new absolute JSONL path in an owner-only directory outside the disposable root")
    args = parser.parse_args()
    check(args.binary, args.diagnostic_output)
