#!/usr/bin/env python3
"""Exercise grouped completion through shipped stdio, the API and PostgreSQL."""

from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
import json
import os
import select
import subprocess
import sys
from uuid import uuid4

from disposable_host import DisposableHost, ProvidedCluster, require


@contextmanager
def facade(host, native, binary):
    command = [binary, "mcp", *host.connection("worker"), "--repo", host.repo,
               "--task", "group-reply", "--run", "fixture", "--messaging",
               "--native-session", native]
    environment = dict(host.env, CAIRN_DATABASE_URL="host=/absent-facade-client dbname=denied")
    with subprocess.Popen(command, env=environment, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          text=True) as process:
        sequence = 0

        def send(message):
            process.stdin.write(json.dumps(dict(message, jsonrpc="2.0")) + "\n")
            process.stdin.flush()

        def request(method, params):
            nonlocal sequence
            sequence += 1
            send(dict(id=sequence, method=method, params=params))
            require(select.select([process.stdout], [], [], 15)[0], f"{method} timed out")
            response = json.loads(process.stdout.readline())
            require(response.get("id") == sequence and "result" in response, str(response))
            return response["result"]

        def call(tool, **arguments):
            result = request("tools/call", dict(name="cairn_" + tool, arguments=arguments))
            require(not result.get("isError"), str(result))
            return json.loads(result["content"][0]["text"])

        try:
            initialized = request("initialize", dict(protocolVersion="2025-06-18", capabilities={},
                                  clientInfo=dict(name="group-reply-fixture", version="1")))
            require(initialized["serverInfo"]["name"] == "cairn", "wrong stdio server")
            send(dict(method="notifications/initialized", params={}))
            yield call
        finally:
            process.stdin.close()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=5)
                raise
            require(process.returncode == 0, f"MCP process exited {process.returncode}")


def check(binary, legacy_binary):
    cluster = ProvidedCluster.from_environment()
    repo = "fixture:mcp-group-reply"
    with DisposableHost.start(cluster, binary=binary, repo=repo, database="cairn_mcp_group_reply",
                              home=cluster.root / "mcp-group-reply-home") as host:
        def register(role):
            return host.agent(role, "agent-register", dict(
                request_id=str(uuid4()), binding="mcp-group-reply", native_session_id=role,
                metadata=dict(harness="codex", project="cairn", workspace="/fixture/cairn",
                              state="idle", delivery_mode="existing-session")))

        sender, worker = register("sender"), register("worker")
        source = host.agent("sender", "create", dict(request_id=str(uuid4()), draft=dict(
            kind="note", body="Report the fixture status.", claim_type="self", sensitivity="shareable",
            scope=dict(repo=repo, task_id="group-reply", run_id="fixture"))))

        def publish(correlation=None):
            group = dict(deadline=(datetime.now(timezone.utc) + timedelta(minutes=5)).isoformat(),
                         partial_policy="all")
            request = dict(request_id=str(uuid4()), kind="request", response_group=group,
                           ref=dict(record_id=source["record_id"], version=source["version"]),
                           destination=dict(type="agent", name=worker["inbox"]))
            if correlation:
                request["correlation_id"] = correlation
            return host.agent("sender", "event-publish", request, session=sender)

        def group_status(event):
            return host.agent("sender", "event-group", dict(event_id=event["event_id"]), session=sender)

        def complete_args(call, event):
            claimed = call("inbox")["delivery"]
            require(claimed["event_id"] == event["event_id"] and claimed["from"] == sender["inbox"], claimed)
            require(claimed["correlation_id"] == event["correlation_id"], claimed)
            return dict(request_id=str(uuid4()), delivery_id=claimed["delivery_id"],
                        lease_id=claimed["lease_id"], summary="Fixture result", body="Fixture status verified.")

        with facade(host, worker["native_session_id"], binary) as call:
            for correlation in (None, str(uuid4())):
                event = publish(correlation)
                args = complete_args(call, event)
                done = call("complete", **args)
                status = group_status(event)
                require(done["delivery"]["state"] == "handled" and done.get("reply_event_id"), done)
                require(status["state"] == "collected" and status["responded"] == 1 and
                        [ob["disposition"] for ob in status["observations"]] == ["responded"], status)
                member = status["members"][0]
                require(member["ref"] == done["delivery"]["result"] and
                        member["response_event_id"] == done["reply_event_id"] and
                        member["consumer"] == worker["inbox"], member)
                require(call("complete", **args) == done and group_status(event) == status, "retry altered the reply")
                print(f"MCP grouped completion passed ({'custom' if correlation else 'default'} correlation)")

        if legacy_binary:
            event = publish(str(uuid4()))
            with facade(host, worker["native_session_id"], legacy_binary) as old:
                args = complete_args(old, event)
                legacy = old("complete", **args)
                require(legacy["delivery"]["state"] == "handled" and legacy.get("reply_event_id"), legacy)
            initial = group_status(event)
            require(initial["state"] == "open" and initial["responded"] == 0 and
                    [ob["disposition"] for ob in initial["observations"]] == ["unmatched"] and
                    initial["observations"][0]["event_id"] == legacy["reply_event_id"], initial)
            tables = "agent_event", "agent_delivery", "memory_record", "agent_response_observation"
            counts = [host.count(table) for table in tables]
            with facade(host, worker["native_session_id"], binary) as current:
                replay = current("complete", **args)
                error = replay.get("reply_error", "")
                require(replay.get("reply_pending") and "IDEMPOTENCY_CONFLICT" in error and
                        "changed arguments under the same request_id" in error and
                        "older MCP facade committed without correlation" in error and
                        f"authorized group owner can inspect observations with `cairn response-group {event['event_id']}`" in error and
                        not replay.get("reply_event_id") and
                        replay["delivery"]["result"] == legacy["delivery"]["result"], replay)
            owner_inspection = ["response-group", *host.connection("sender", sender), event["event_id"]]
            require(host.command(owner_inspection) == initial, "owner CLI inspection differs from the raw operation")
            recipient_inspection = ["response-group", *host.connection("worker", worker), event["event_id"]]
            host.command(recipient_inspection, expected="NOT_FOUND")
            require([host.count(table) for table in tables] == counts and group_status(event) == initial,
                    "upgrade replay changed the committed result, event, delivery, or observation")
            print("MCP legacy binary reproduction and upgrade replay passed")
        else:
            print("MCP cross-binary upgrade check skipped (no CAIRN_MCP_GROUP_REPLY_LEGACY_BINARY)")


if __name__ == "__main__":
    check(sys.argv[1], os.environ.get("CAIRN_MCP_GROUP_REPLY_LEGACY_BINARY"))
