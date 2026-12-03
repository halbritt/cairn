#!/usr/bin/env python3
"""Upgrade a live schema-098 fixture and exercise campaign editing over the shipped transports."""

from contextlib import contextmanager
from hashlib import sha256
from http.client import HTTPConnection
import json
from pathlib import Path
import re
import secrets
import select
import subprocess
import sys
import tempfile

from check_scoped_coordination_recipe import Recipe, ref, uid
from disposable_host import DisposableHost, ProvidedCluster, ProvidedDatabase, require, short_socket_path, write_private


ROOT = Path(__file__).resolve().parents[1]
BASE = "67251332c1de03ba246fb34a8d1b0067c6976d28"
CAMPAIGN = "release"
ROLES = ("coordinator", "worker", "editor", "successor", "solo")
SCOPE = {"repo": "fixture:documentarian-release", "task_id": "*", "run_id": "*"}


@contextmanager
def facade(fixture, role, editor=False):
    """Drive a fresh MCP process with the same registered native conversation ID."""
    host = fixture.host
    command = [host.binary, "mcp", *host.connection(role), "--repo", host.repo,
               "--task", "release-check", "--run", "fixture", "--messaging",
               "--native-session", fixture.registrations[role]["native_session_id"]]
    if editor:
        command.append("--documentarian")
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
            result = request("tools/call", {"name": "cairn_" + tool, "arguments": arguments})
            require(not result.get("isError"), str(result))
            return json.loads(result["content"][0]["text"])

        try:
            init = request("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                          "clientInfo": {"name": "release-fixture", "version": "1"}})
            require(init["serverInfo"]["name"] == "cairn", "wrong stdio server")
            send({"method": "notifications/initialized", "params": {}})
            names = {tool["name"] for tool in request("tools/list", {})["tools"]}
            require(("cairn_documentarian_apply" in names) == editor, "wrong editorial tool profile")
            yield call
        finally:
            process.stdin.close()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
                raise
            require(process.returncode == 0, f"MCP process exited {process.returncode}")


def build_prior_binary(work):
    source = work / "prior-source"
    source.mkdir()
    archive = work / "prior.tar"
    subprocess.run(["git", "archive", "--output", archive, BASE], cwd=ROOT, check=True, timeout=120)
    subprocess.run(["tar", "-xf", archive, "-C", source], check=True, timeout=120)
    binary = work / "cairn-098"
    subprocess.run(["go", "build", "-o", binary, "./cmd/cairn"], cwd=source, check=True, timeout=300)
    return binary


def seed_prior(f):
    for role in ROLES:
        f.register(role)
    body = "Handoff: Cairn / release fixture\n\nResume the prior workstream."
    checkpoint = f.source("worker", body, "*")
    task = f.source("coordinator", "Complete the schema-098 assignment.", "prior-task")
    event = f.publish("coordinator", {"kind": "request", "ref": ref(task),
                                     "destination": {"type": "agent", "name": f.inbox("worker")}})
    delivery = f.next("worker")
    require(delivery["event"]["event_id"] == event["event_id"], "wrong schema-098 request")
    flags = ["--request-id", uid(), "--lease", delivery["lease_id"], "--repo", f.repo,
             "--shareable", "--stdin", delivery["delivery_id"]]
    result = f.agent("worker", "complete", "Selected schema-098 result", args=flags)["result"]
    old_versions = [f.agent("worker", "history", ref(r)) for r in (checkpoint, result)]
    for history, expected in zip(old_versions, (body, "Selected schema-098 result")):
        version = history["versions"][0]
        require(version["body"] == expected and version["scope"] == SCOPE,
                "schema-098 checkpoint or completion was not repository-scoped")
    return old_versions, flags


def team(f, op, *args):
    return f.host.command(["team", op, *f.host.connection("coordinator", f.session("coordinator")),
                           "--repo", f.repo, "--campaign", CAMPAIGN, *args])


def enroll(f, who, role, *args):
    return team(f, "set-member", "--member", f.inbox(who), "--lead", f.inbox("coordinator"),
                "--role", role, *args)


def check_offline_views(f, brief):
    hold = "Release awaits independent verification."
    f.host.command(["ledger", "set", *f.host.connection("coordinator", f.session("coordinator")),
                    "--repo", f.repo, "--campaign", CAMPAIGN, "--kind", "hold", "--key", "release-check",
                    "--status", "active", "--summary", hold, "--owner", f.inbox("editor")])
    # Only the operator's database and empty bindings directory belong to this server.
    host = f.host
    bindings = host.home / "empty-bindings"
    bindings.mkdir()
    token = secrets.token_hex(32)
    token_file = host.home / "swarm.token"
    write_private(token_file, token)
    command = [host.binary, "swarm", "serve", "--collection", f.repo, "--port", "0", "--token-file",
               token_file, "--bindings", bindings, "--prompt-lines=false"]
    with subprocess.Popen(command, env=dict(host.env, PATH=str(bindings)), stderr=subprocess.PIPE,
                          stdout=subprocess.DEVNULL, text=True) as server:
        try:
            require(select.select([server.stderr], [], [], 15)[0], "Swarm View startup timed out")
            match = re.search(r"http://127\.0\.0\.1:(\d+)/", server.stderr.readline())
            require(match, "disposable Swarm View did not start")
            port = int(match[1])
            conn = HTTPConnection("127.0.0.1", port, timeout=15)
            try:
                conn.request("POST", "/api/auth/login", json.dumps({"token": token}),
                             {"Content-Type": "application/json", "Origin": f"http://127.0.0.1:{port}"})
                login = conn.getresponse()
                require(login.status == 200 and json.load(login)["ok"], "Swarm View login failed")
                cookie = login.getheader("Set-Cookie").split(";", 1)[0]

                def get(path):
                    conn.request("GET", path, headers={"Cookie": cookie})
                    response = conn.getresponse()
                    require(response.status == 200, f"{path} returned {response.status}")
                    return json.load(response)

                campaign, = [line for line in get("/api/swarm/plant")["census"]["lines"]
                             if line["id"] == "campaign:" + CAMPAIGN]
                line = get("/api/swarm/line?id=campaign:" + CAMPAIGN)["line"]
                require(campaign["headline"] == brief["headline"] and campaign["brief_as_of"] == brief["as_of"]
                        and ref(line["brief"]) == ref(brief) and line["brief"]["body"] == brief["body"],
                        "Plant or Line lost the dated brief during the editor outage")
                require(any(g["kind"] == "hold" and g["title"] == hold and g["assignee"]
                            for g in line["gates"]), "the new hold and its owner are missing from Line")
            finally:
                conn.close()
        finally:
            server.terminate()
            try:
                server.wait(timeout=8)
            except subprocess.TimeoutExpired:
                server.kill()
                server.wait()
                raise


def enroll_and_resume(f, old_versions):
    # Verify the exact old versions before/after enrollment; the legacy checkpoint is then resumed.
    team(f, "set-campaign", "--root-agent", f.inbox("coordinator"), "--shareable")
    enroll(f, "editor", "documentarian")
    enroll(f, "worker", "worker")
    for old in old_versions:
        current = f.agent("worker", "history", {"record_id": old["record_id"], "version": 1})
        require(current == old, "migration or enrollment altered a retained record")
    checkpoint = old_versions[0]
    resumed = f.agent("worker", "workstream-checkpoint", {
        "request_id": uid(), "repo": f.repo, "sensitivity": "shareable",
        "previous": {"record_id": checkpoint["record_id"], "version": checkpoint["current_version"]},
        "body": checkpoint["versions"][0]["body"] + "\nPrevious state recovered."})
    require(resumed["record_id"] == checkpoint["record_id"] and resumed["version"] == 2,
            "recovery forked or replaced the schema-098 checkpoint")

    return resumed


def review_first_batch(f):
    with facade(f, "solo") as tool:
        solo = tool("remember", request_id=uid(), shareable=True, body="Independent ad-hoc note.")
        version = tool("history", **ref(solo))["versions"][0]
        require("documentarian" not in solo and version["scope"] == SCOPE, "ad-hoc note was routed")
    with facade(f, "worker") as tool:
        args = dict(request_id=uid(), shareable=True, body="Worker observed a green release check.")
        saved = tool("remember", **args)
        require(saved == tool("remember", **args), "routed write retry changed receipt")
        route = saved["documentarian"]
        require(route["proposal"] == ref(saved) and route["disposition"] == "pending"
                and route["holder"] == f.inbox("editor") and route["campaign"] == CAMPAIGN,
                "ordinary worker did not receive an attributed pending receipt")
        worker_record = tool("history", **ref(saved))["versions"][0]
        require(args["body"] in worker_record["body"] and worker_record["observed_writer"] == f.inbox("worker"),
                "worker proposal lost its source or writer")
        correction = tool("edit", request_id=uid(), record_id=solo["record_id"], expected_version=1,
                          body="Use an independent reviewer for the release.")
        corrected = correction["documentarian"]
        original = tool("history", **ref(solo))
        require(ref(correction) == ref(solo) == corrected["target"] and original["current_version"] == 1
                and original["versions"][0]["body"] == "Independent ad-hoc note.",
                "the proposed edit overwrote the independent note")

    pulse = dict(repo=f.repo, campaign=CAMPAIGN, request_id=uid())
    require(f.agent("editor", "documentarian-pulse", pulse)["state"] == "waiting", "early pulse")
    # Simulate the quiet deadline without spending 90 seconds on each fixture run.
    f.host.sql("UPDATE cairn.documentarian_change SET created_at=now()-interval '91 seconds'")
    wake = f.agent("editor", "documentarian-pulse", pulse)
    require(wake["state"] == "published" and f.agent("editor", "documentarian-pulse", pulse) == wake,
            "pulse did not publish exactly once")
    role = "role/" + CAMPAIGN + "/documentarian"
    notice = f.next("editor")
    event = notice["event"]
    require(event["event_id"] == wake["event_id"] and event["kind"] == "notice"
            and event["routing"]["role_address"] == role, "sync notice missed the role")
    require("Claim the next batch" in f.agent("editor", "history", event["ref"])["versions"][0]["body"],
            "editor could not read the pinned sync instruction")

    claim = dict(campaign=CAMPAIGN, request_id=uid())
    with facade(f, "editor", editor=True) as tool:
        delta = tool("documentarian_claim", **claim)
        proposal, = [e for e in delta["entries"] if e.get("source") == route["proposal"]]
        topic_source, = [e for e in delta["entries"] if e.get("source") == corrected["proposal"]]
    f.host.restart_server()
    with facade(f, "editor", editor=True) as tool:
        require(tool("documentarian_claim", **claim) == delta, "restart lost or changed the batch")
        topic = "projects/release/review"
        edit = dict(campaign=CAMPAIGN, request_id=uid(), token=delta["token"],
                    dispositions={str(proposal["id"]): "accepted", str(topic_source["id"]): "accepted"},
                    topics=[dict(key=topic, body="Use an independent reviewer.", expected_version=0,
                                 evidence=[topic_source["id"]])],
                    brief=dict(headline="Release check passed", body="The worker verified the release.",
                               expected_version=0, evidence=[proposal["id"]]))
        written = tool("documentarian_apply", **edit)
        require(written == tool("documentarian_apply", **edit) and written["processed"] == len(delta["entries"]),
                "lost-reply retry duplicated the edit")
        status = tool("documentarian_status", campaign=CAMPAIGN, topic=topic, evidence=[proposal["id"]])
        require(ref(status["topic"]) == written["topics"][topic] and status["topic"]["body"] == edit["topics"][0]["body"],
                "the sourced topic could not be reopened by key")
        require(ref(status["brief"]) == written["brief"] and status["pending"] == 0
                and status["brief"]["headline"] == edit["brief"]["headline"]
                and status["evidence"][0]["source"] == route["proposal"], "missing sourced brief")
    f.settle("editor", notice)
    require(f.next("editor") is None, "sync notice was delivered twice")

    return status["brief"], pulse


def transfer_and_unenroll(f, brief, pulse, checkpoint, resumed):
    role = "role/" + CAMPAIGN + "/documentarian"
    question = f.source("coordinator", "What does the current release brief say?", "release-question")
    direct = f.publish("coordinator", {"kind": "request", "ref": ref(question), "correlation_id": uid(),
                                       "destination": {"type": "agent", "name": role}})
    stopped = f.host.agent("editor", "agent-leave", f.session("editor"))
    require(stopped["stopped"] and not stopped["online"], "former editor did not stop")
    check_offline_views(f, brief)
    f.register("worker")
    recovered = f.agent("worker", "workstream-checkpoint", {
        "request_id": uid(), "repo": f.repo, "sensitivity": "shareable", "previous": ref(resumed),
        "body": checkpoint["versions"][0]["body"] + "\nResumed in a replacement execution."})
    require(recovered["record_id"] == resumed["record_id"] and recovered["version"] == 3,
            "replacement worker lost the legacy workstream while its editor was offline")
    with facade(f, "worker") as tool:
        waiting = tool("remember", request_id=uid(), shareable=True, body="Observed during editor outage.")
        require(waiting["documentarian"]["editor_online"] is False, "offline proposal lacked a receipt")
    enroll(f, "successor", "documentarian", "--expected-binding-revision", "1")
    f.register("editor")
    f.agent("editor", "documentarian-pulse", pulse, expected="AUTHORITY_DENIED")
    require(f.next("editor") is None, "transferred role request leaked to the former editor")
    delivery = f.next("successor")
    require(delivery["event"]["event_id"] == direct["event_id"]
            and delivery["event"]["routing"]["role_address"] == role, "lost transferred role request")
    require(f.agent("successor", "history", delivery["event"]["ref"])["versions"][0]["body"]
            == question["body"], "successor failed to read exact question")
    completed = f.agent("successor", "complete", "The release check passed.",
                        args=["--request-id", uid(), "--lease", delivery["lease_id"], "--repo", f.repo,
                              "--shareable", "--stdin", delivery["delivery_id"]])
    result = ref(completed["result"])
    scope = f.agent("successor", "history", result)["versions"][0]["scope"]
    require(scope["task_id"] == "coordination-result/" + delivery["delivery_id"] and scope["run_id"] == "*",
            "current completion did not use the delivery task scope")
    response = f.publish("successor", {"kind": "response", "ref": result,
                                       "destination": {"type": "agent", "name": direct["from"]},
                                       "causation_id": direct["event_id"], "correlation_id": direct["correlation_id"]})
    returned = f.next("coordinator")
    require(returned["event"]["event_id"] == response["event_id"]
            and returned["event"]["causation_id"] == direct["event_id"] and returned["event"]["ref"] == result,
            "coordinator did not receive the causal response")
    f.settle("coordinator", returned)
    with facade(f, "successor", editor=True) as tool:
        backlog = tool("documentarian_claim", request_id=uid(), campaign=CAMPAIGN)
        pending, = [e for e in backlog["entries"] if e.get("source") == ref(waiting)]
        review = tool("documentarian_apply", request_id=uid(), campaign=CAMPAIGN, token=backlog["token"],
                      dispositions={str(pending["id"]): "declined"})
        require(review["processed"] == len(backlog["entries"]) and "brief" not in review,
                "successor could not dispose of the offline backlog without changing the brief")
    team(f, "set-member", "--member", f.inbox("successor"), "--inactive", "--expected-binding-revision", "2")
    with facade(f, "worker") as tool:
        after = tool("remember", request_id=uid(), shareable=True, body="Guidance after unenrollment.")
        version = tool("history", **ref(after))["versions"][0]
        require("documentarian" not in after and version["scope"] == SCOPE, "unenrollment still routed guidance")


def check():
    cluster = ProvidedCluster.from_environment()
    candidate = cluster.binary(sys.argv[1])
    database = ProvidedDatabase(cluster.create_database("cairn_documentarian_upgrade", migrated=False))
    with tempfile.TemporaryDirectory(prefix="documentarian-upgrade-", dir=cluster.root) as directory:
        work = Path(directory)
        old = build_prior_binary(work)
        socket = short_socket_path(work / "api.sock", root=cluster.root, label="doc-release")
        with DisposableHost.start(database, repo=SCOPE["repo"], binary=old, home=work / "home",
                                  roles=ROLES, serve=False, socket_path=socket) as host:
            host.operator("migrate")
            schema = "SELECT max(version) FROM public.cairn_migration"
            require(int(host.sql(schema)) == 98, "prior binary did not install schema 098")
            host.start_server()
            fixture = Recipe(host, {})
            old_versions, old_completion_flags = seed_prior(fixture)
            host.stop_server()
            host.binary = candidate
            host.operator("migrate")
            migrations = sorted((ROOT / "core" / "schema").glob("*.sql"))
            expected = {str(int(sql.name.split("_", 1)[0])): sha256(sql.read_bytes()).hexdigest()
                        for sql in migrations}
            registered = json.loads(host.sql(
                "SELECT json_object_agg(version, encode(digest, 'hex')) FROM public.cairn_migration"))
            require(registered == expected, "upgraded schema differs from the candidate migration manifest")
            host.start_server()
            replayed = fixture.agent("worker", "complete", "Selected schema-098 result",
                                     args=old_completion_flags)["result"]
            require(replayed == {"record_id": old_versions[1]["record_id"], "version": 1},
                    "upgraded CLI failed to replay the old wildcard result")
            resumed = enroll_and_resume(fixture, old_versions)
            brief, pulse = review_first_batch(fixture)
            transfer_and_unenroll(fixture, brief, pulse, old_versions[0], resumed)
    print("Documentarian release passed: 098 upgrade, checkpoint recovery, MCP routing, coalesced role "
          "notice, restart/retry, sourced brief and topic, offline Plant/Line, transferred request, "
          "causal response and unenrollment.")


if __name__ == "__main__":
    check()
