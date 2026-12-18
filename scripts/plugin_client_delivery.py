"""Inbox delivery and old-route migration in the real Claude Code and Codex
programs with the Cairn plugins (CAIRN-1133, design real-client check items
4 and 8).

check_plugin_clients.py calls run_delivery_and_migration(fixture, client,
binary) with its Fixture: one disposable Cairn store with a named hosted
profile per client and a "sender" profile. This module makes its own
account homes under fixture.root, never the ones the caller uses, and runs
the client against a loopback stand-in for its model provider. No account,
credential, hosted model or live inbox is used; every request is a synthetic
one published in the disposable store.

4. Inbox. A fresh plugin install (messaging) registers the session. While
   the model is busy, the sender publishes two requests to that session: one
   whose admission window closes in two seconds and one without a window.
   The stand-in waits past the window, then ends the turn. The Stop hook
   delivers the open request; the stand-in reads its exact source and runs
   the context's finish_reply through the client's own shell tool. The open
   request is handled in one attempt, and the sender receives exactly one
   response caused by it, carrying the exact result version and body. The
   closed request is never claimed, never written to an inbox context and
   never reaches the model.
   Claimed lease (both clients): the fixture expires one claimed delivery
   of its own synthetic event in its own disposable database. "late": the
   model has read the source; the lease expires; its finish_reply is still
   accepted, marked late, because the session's attempt holds the delivery.
   "stale": the lease expires as soon as the request is delivered; renewing
   that exact claim with the session's credentials is refused STALE_LEASE;
   the turn ends without acting, nothing is completed, and the request is
   neither claimed again nor shown to the model again.
8. Migration. In another empty account an older Cairn route is set up with
   the client's or Cairn's own tool: `cairn connect` for Codex, and
   `claude mcp add-json --scope user` for Claude Code. The plugin install is
   pending and keeps the old mcpServers/mcp_servers "cairn" entry unchanged.
   Codex refuses switch until its hooks are approved; the fixture approves
   them in the throwaway account, as the owner would in /hooks. Switch
   removes the old entry and turns the record active. Undo turns it off and
   restores the old files byte for byte, including the entry.

Negative controls: each assertion is also run against an observation that
must fail it (a request that was not delivered, a delivered one, a changed
byte, a switch before approval).
"""
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import threading
import time
import tomllib
import uuid
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import codex_app_server_session as cas
import codex_loopback_fixture as clf
from check_claude_tools import response_events
from native_tool_results import _successful_response, source_read_succeeded

LIVE = "Plugin delivery fixture: confirm the orchard ledger rotation date."
CLOSED = "Plugin delivery fixture: this request's admission window has closed."
RESULT = "Plugin delivery fixture handled the request."
WINDOW = 2.0  # seconds before the closed request's admission expires


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def fails(check, *args):
    """A negative control: the assertion must reject this observation."""
    try:
        check(*args)
    except AssertionError:
        return True
    return False


# Assertions shared by the positive runs and the negative controls.

def assert_delivered(seen):
    """seen: what one request went through (see Inbox.evidence)."""
    require(seen["context"], "no inbox context was written for the request")
    require(seen["in_model"], "the inbox context did not reach the model")
    require(seen["state"] == "handled" and seen["attempts"] == 1,
            f"delivery {seen['state']} after {seen['attempts']} attempts")
    require(seen["source_read"] and seen["settled"], "the model did not read the source and settle it")
    reply = seen.get("reply") or {}
    require(reply.get("count") == 1 and reply.get("to_sender") is True and reply.get("matches_result")
            and reply.get("body") == RESULT,
            f"the sender did not receive exactly one reply caused by the request with the result: {reply}")


def assert_not_delivered(seen):
    require(not seen["context"], "an inbox context was written for the request")
    require(not seen["in_model"], "the request reached the model")
    # Never claimed: still pending, or failed by Cairn because its admission
    # window closed, with no attempt either way.
    require(seen["attempts"] == 0 and (seen["state"] == "pending" or
                                      (seen["state"] == "failed" and seen.get("code") == "admission_expired")),
            f"delivery {seen['state']} ({seen.get('code')}) after {seen['attempts']} attempts")


def assert_identical(before, after):
    """before, after: {path: bytes or None}."""
    require(set(before) == set(after), f"files {sorted(before)} != {sorted(after)}")
    changed = [p for p in before if before[p] != after[p]]
    require(not changed, f"undo did not restore {changed}")


def snapshot(paths):
    return {str(p): (Path(p).read_bytes() if Path(p).exists() else None) for p in paths}


class Account:
    """An empty user home, account home and work directory for one part."""

    def __init__(self, fixture, client, binary, part, *, role=None):
        self.fixture, self.client, self.part = fixture, client, part
        self.role = role or client
        self.user = fixture.root / f"{client}-{part}-user"
        self.account = self.user / ("." + client)
        self.work = fixture.outside / f"{client}-{part}-work"
        for path in (self.user, self.user / "run", self.account, self.work, self.work / ".git"):
            path.mkdir(mode=0o700, parents=True)
        programs = fixture.root / f"{client}-{part}-programs"
        programs.mkdir(mode=0o700)
        if client == "claude":
            # The hooks find the client process by its executable under the
            # native installer's versions directory.
            versions = self.user / ".local/share/claude/versions"
            versions.mkdir(mode=0o700, parents=True)
            installed = versions / Path(binary).name
            try:
                os.link(binary, installed)
            except OSError:
                shutil.copy2(binary, installed)
            binary = str(installed)
        (programs / client).symlink_to(binary)
        self.binary = str(programs / client)
        keep = {k: os.environ[k] for k in ("LANG", "LC_ALL", "TERM", "TMPDIR") if k in os.environ}
        self.env = dict(keep, PATH=os.pathsep.join([str(programs), "/usr/bin", "/bin"]), HOME=str(self.user),
                        CAIRN_HOME=str(fixture.host.home), XDG_CONFIG_HOME=str(self.user / ".config"),
                        XDG_DATA_HOME=str(self.user / ".local/share"), XDG_STATE_HOME=str(self.user / ".local/state"),
                        XDG_CACHE_HOME=str(self.user / ".cache"), XDG_RUNTIME_DIR=str(self.user / "run"))
        if client == "claude":
            self.env.update(CLAUDE_CONFIG_DIR=str(self.account), CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1",
                            DISABLE_AUTOUPDATER="1", ENABLE_TOOL_SEARCH="false", ANTHROPIC_API_KEY="fixture-only")
        else:
            self.env.update(CODEX_HOME=str(self.account))

    def cairn(self, *args, expected_ok=True):
        envelope, proc = self.fixture.cairn(list(args), self.env, self.work, expected_ok=expected_ok)
        return envelope, proc

    def install(self):
        envelope, _ = self.cairn("plugin", "install", self.client, "--home", str(self.account),
                                 "--profile", self.fixture.profile(self.role), "--collection", self.fixture.repo)
        return envelope["data"]

    def status(self, install_id):
        return self.fixture.status(install_id, self.env, self.work)


# Codex app-server helpers.

def codex_connect(account, *, dispose=cas.AppServerProcess.stop):
    process = cas.AppServerProcess.spawn([account.binary, "app-server", "--stdio"], env=account.env, cwd=account.work)
    rpc = None
    try:
        rpc = cas.WireCaller(cas.StdioWire(process), deadline=time.monotonic() + 240)
        rpc.call("initialize", dict(clientInfo=dict(name="cairn-plugin-delivery", version="1"),
                                    capabilities=dict(experimentalApi=True)))
        rpc.notify("initialized")
    except BaseException:
        try:
            if rpc is not None:
                rpc.close()
        finally:
            dispose(process)
        raise
    return process, rpc


def codex_approve(account, install_id, *, dispose=cas.AppServerProcess.stop):
    """The owner's /hooks step, done in this throwaway account only."""
    process, rpc = codex_connect(account, dispose=dispose)
    try:
        listed = rpc.call("hooks/list", dict(cwds=[str(account.work)]))
        hooks = [h for entry in listed.get("data", []) for h in entry.get("hooks", [])
                 if h.get("pluginId") == "cairn@" + install_id]
        require(hooks and all(h.get("trustStatus") == "untrusted" for h in hooks),
                f"hooks before approval {[(h.get('eventName'), h.get('trustStatus')) for h in hooks]}")
        for hook in hooks:
            rpc.call("config/value/write", dict(
                filePath=str(account.account / "config.toml"),
                keyPath="hooks.state." + json.dumps(hook["key"]) + ".trusted_hash",
                value=hook["currentHash"], mergeStrategy="replace"))
        return len(hooks)
    finally:
        try:
            rpc.close()
        finally:
            dispose(process)


class Inbox:
    """The stand-in model's inbox steps, shared by both providers.

    First marked request: publish the closed-window request and the open
    one to the busy session, wait past the window, end the turn. After the
    Stop hook delivers: read the source, then complete, then end."""

    def __init__(self, fixture, account, install_id):
        self.f, self.account, self.install_id = fixture, account, install_id
        self.native = None
        self.sent = {}
        self.lock = threading.Lock()
        self.texts = []  # every model request body as text
        self.failures = []
        record = fixture.record(install_id)
        config = json.loads(Path(record["generation"]["coordination_config"]["path"]).read_text())
        self.state_dir = Path(config["state_dir"])
        self.done = threading.Event()
        self.publishing, self.published = threading.Lock(), False

    def publish_once(self):
        """Publish on the first marked request only. Claude Code may send
        two model requests at once, and only one may publish."""
        with self.publishing:
            if self.published:
                return False
            self.published = True
            self.publish()
            return True

    def publish(self):
        target = self.session()
        self.publish_requests(target)

    def session(self):
        deadline = time.monotonic() + 10
        while True:
            agents = self.f.host.command(["agents", "list", "--socket", str(self.f.host.socket),
                                          "--token-file", str(self.f.host.token(self.account.client)),
                                          "--harness", self.account.client], label="agents list")["agents"]
            target = [a for a in agents if a.get("native_session_id") == self.native]
            busy = len(target) == 1 and target[0]["metadata"].get("state") == "busy"
            if busy or time.monotonic() > deadline:
                break
            time.sleep(0.5)
        require(len(target) == 1, f"session {self.native} registered {len(target)} times: {agents}")
        require(target[0]["metadata"].get("state") == "busy", f"session not busy: {target[0]['metadata']}")
        return target[0]

    def publish_requests(self, target):
        closes = datetime.now(timezone.utc) + timedelta(seconds=WINDOW)
        for name, body, extra in (("closed", CLOSED, dict(admission_expires_at=closes.isoformat())), ("live", LIVE, {})):
            source = self.f.host.agent("sender", "create", dict(request_id=str(uuid.uuid4()), draft=dict(
                kind="note", body=body, scope=dict(repo=self.f.repo, task_id="*", run_id="*"),
                claim_type="self", sensitivity="shareable")))
            event = self.f.host.agent("sender", "event-publish", dict(
                request_id=str(uuid.uuid4()), kind="request", ref=dict(record_id=source["record_id"], version=source["version"]),
                destination=dict(type="agent", name=target["inbox"]), **extra))
            self.sent[name] = dict(event, source=source)
        # The sender's own inbox, as the request named it.
        inspected = self.f.host.agent("sender", "event-status", args=(self.sent["live"]["event_id"],))
        self.sent["live"]["source_from"] = (inspected.get("event") or {}).get("from")
        time.sleep(max(0.0, (closes - datetime.now(timezone.utc)).total_seconds()) + 1.0)

    def context(self, name):
        event = self.sent.get(name, {}).get("event_id")
        for path in (self.state_dir / "inbox").glob("*.json"):
            try:
                data = json.loads(path.read_text())
            except ValueError:
                continue
            if data.get("event_id") == event:
                return path, data
        return None, None

    def step(self, text, results):
        """The next action: ("publish"|"end"|"read"|"complete"|"final", command)."""
        with self.lock:
            self.texts.append(text)
        if self.publish_once():
            return "end", None
        path, context = self.context("live")
        if path is None or str(path) not in text:
            return "end", None
        if "source" not in results:
            return "read", "printf %s " + shlex.quote(json.dumps(context["read_input"])) + " | " + shlex.join(context["read"])
        if "completion" not in results:
            return "complete", "printf %s " + shlex.quote(RESULT) + " | " + shlex.join(context["finish_reply"])
        self.done.set()
        return "final", None

    def evidence(self, name, results):
        event = self.sent[name]
        status = self.f.host.agent("sender", "event-status", args=(event["event_id"],))
        deliveries = status.get("deliveries") or [{}]
        path, context = self.context(name)
        body = LIVE if name == "live" else CLOSED
        seen = dict(context=path is not None, in_model=any(body in t or (path and str(path) in t) for t in self.texts),
                    state=deliveries[0].get("state"), code=deliveries[0].get("code"),
                    attempts=deliveries[0].get("attempts", 0),
                    source_read=False, settled=False)
        if name == "live" and context:
            seen["source_read"] = "source" in results and source_read_succeeded(results["source"], context["source"], LIVE)
            finished = (_successful_response(results["completion"]) or {}).get("data") or {} \
                if "completion" in results else {}
            seen["settled"] = bool(finished.get("completion_committed") and finished.get("reply_committed"))
            seen["reply"] = self.reply(event["event_id"], finished.get("result"))
        return seen

    def reply(self, request_event, result):
        """The response the sender received: its cause, its destination and
        the exact version of its result."""
        events = self.f.host.agent("sender", "event-list", dict(repo=self.f.repo, limit=100)).get("events") or []
        replies = [e for e in events if e.get("kind") == "response" and e.get("causation_id") == request_event]
        out = dict(count=len(replies), to_sender=False, matches_result=False, body=None)
        if len(replies) == 1:
            reply = replies[0]
            ref = reply.get("ref") or {}
            out["to_sender"] = (reply.get("destination") or {}).get("name") == self.sent["live"]["source_from"]
            out["matches_result"] = bool(result) and (ref.get("record_id"), ref.get("version")) == \
                (result.get("record_id"), result.get("version"))
            versions = self.f.host.agent("sender", "history", dict(record_id=ref.get("record_id"),
                                                                   version=ref.get("version"))).get("versions") or []
            exact = [v for v in versions if v.get("version") == ref.get("version")]
            out["body"] = exact[0].get("body") if len(exact) == 1 else None
            if not out["to_sender"]:
                out["destination"] = reply.get("destination")
        return out


class ClaudeProvider:
    def __init__(self, inbox, *, marker="DELIVERYMARK", tool_ids=None):
        self.inbox, self.results, self.failures = inbox, {}, []
        provider = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                self.reply(b'{"data":[]}', "application/json")

            def do_POST(self):
                size = int(self.headers.get("Content-Length", "0"))
                body = json.loads(self.rfile.read(size) or b"{}") if size <= 16 * 1024 * 1024 else {}
                if "/messages" not in self.path or "count_tokens" in self.path:
                    return self.reply(b'{"input_tokens":1}', "application/json")
                text = json.dumps(body)
                if marker is not None and marker not in text:
                    return self.reply(response_events("msg_side", body.get("model", "x"), dict(type="text", text="Fixture.")))
                for message in body.get("messages") or []:
                    for block in message.get("content") or [] if isinstance(message.get("content"), list) else []:
                        if block.get("type") == "tool_result":
                            provider.results[block["tool_use_id"]] = block
                try:
                    action, command = provider.inbox.step(text, provider.results)
                    if command:
                        require("Bash" in [t.get("name") for t in body.get("tools") or []], "Bash is not offered")
                        ident = tool_ids(action) if tool_ids else ("source" if action == "read" else "completion")
                        block = dict(type="tool_use", id=ident, name="Bash",
                                     input=dict(command=command, description="Fixture inbox step"))
                    else:
                        block = dict(type="text", text="Done.")
                except Exception as error:  # noqa: BLE001 - reported by the run
                    provider.failures.append(repr(error))
                    block = dict(type="text", text="Fixture failure.")
                self.reply(response_events(f"msg_{uuid.uuid4().hex[:8]}", body.get("model", "x"), block))

            def reply(self, data, kind="text/event-stream"):
                self.send_response(200)
                self.send_header("Content-Type", kind)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    @property
    def url(self):
        return f"http://127.0.0.1:{self.server.server_port}"

    def close(self):
        self.server.shutdown()
        self.server.server_close()


def claude_inbox(fixture, binary):
    account = Account(fixture, "claude", binary, "inbox")
    installed = account.install()
    install_id = installed["id"]
    require(installed.get("inbox") and account.status(install_id).get("state") == "active",
            f"claude install has no active inbox: {installed}")
    inbox = Inbox(fixture, account, install_id)
    return inbox_evidence(inbox, claude_session(fixture, account, inbox))


def claude_session(fixture, account, inbox):
    """One print-mode Claude Code run against the stand-in; its tool results."""
    provider = ClaudeProvider(inbox)
    inbox.native = str(uuid.uuid4())
    env = dict(account.env, ANTHROPIC_BASE_URL=provider.url)
    try:
        proc = subprocess.run([account.binary, "--print", "--verbose", "--output-format", "stream-json",
                               "--model", "sonnet", "--session-id", inbox.native, "--allowedTools", "Bash",
                               "--permission-mode", "dontAsk", "--max-turns", "8", "--",
                               "DELIVERYMARK: finish this task."], cwd=account.work, env=env,
                              stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=300)
        (fixture.root / f"claude-{account.part}-stdout.jsonl").write_text(proc.stdout)
        require(proc.returncode == 0, f"claude exited {proc.returncode}: {proc.stderr[-1500:]}")
        require(not provider.failures, f"stand-in model: {provider.failures}")
        return provider.results
    finally:
        provider.close()


def codex_inbox(fixture, binary):
    inbox, results, approved, hook_runs = codex_session(fixture, binary, "inbox", Inbox)
    out = inbox_evidence(inbox, results)
    out["approved_hooks"] = approved
    out["hook_runs"] = hook_runs
    return out


def codex_session(fixture, binary, part, make_inbox):
    """A fresh, approved Codex account and one app-server turn against the
    stand-in. The run ends when the inbox is done, or for a stale lease when
    the turn completes after the expiry."""
    account = Account(fixture, "codex", binary, part)
    results, failures = {}, []
    inbox_ref = {}

    def handle(request, outputs):
        text = json.dumps(request)
        if "DELIVERYMARK" not in text:
            return clf.message_item(f"msg_{uuid.uuid4().hex[:8]}", "Fixture.")
        results.update(outputs or {})
        try:
            action, command = inbox_ref["inbox"].step(text, results)
            if command:
                clf.assert_exec_tool_declared(request)
                return clf.exec_tool_item("source" if action == "read" else "completion", command, max_output_tokens=2000)
        except Exception as error:  # noqa: BLE001 - reported below
            failures.append(repr(error))
        return clf.message_item(f"msg_{uuid.uuid4().hex[:8]}", "Done.")

    provider = clf.LoopbackResponsesServer(handle, max_requests=60).start()
    try:
        provider.write_config_toml(account.account, check_for_update_on_startup=False)
        installed = account.install()
        install_id = installed["id"]
        approved = codex_approve(account, install_id)
        status = account.status(install_id)
        require(status.get("approval") == "approved" and status.get("state") == "active" and status.get("inbox"),
                f"codex install after approval: {status}")
        inbox = inbox_ref["inbox"] = make_inbox(fixture, account, install_id)
        hook_runs = []
        process, rpc = codex_connect(account)
        try:
            inbox.native = rpc.call("thread/start", dict(cwd=str(account.work), approvalPolicy="never",
                                                         sandbox="danger-full-access"))["thread"]["id"]
            rpc.call("turn/start", dict(threadId=inbox.native, input=[dict(type="text", text="DELIVERYMARK: finish this task.",
                                                                           text_elements=[])]))
            deadline = time.monotonic() + 180
            while not inbox.done.is_set():
                require(time.monotonic() < deadline and not failures,
                        f"codex turn did not finish: {failures}; hook runs {hook_runs}")
                try:
                    note = rpc.next_notification(5)
                except Exception:  # noqa: BLE001 - a quiet interval
                    continue
                if note.get("method") == "hook/completed":
                    run = note.get("params", {}).get("run", {})
                    hook_runs.append(f"{run.get('eventName')}:{run.get('status')}")
                if note.get("method") in cas.TERMINAL_FAILURE_METHODS:
                    raise AssertionError(f"turn ended {note}")
                if note.get("method") == "turn/completed" and getattr(inbox, "expired", None) \
                        and getattr(inbox, "mode", None) == "stale":
                    break
            # Let the final Stop reconcile the attempt.
            time.sleep(2)
        finally:
            rpc.close()
            process.stop()
        require(not failures, f"stand-in model: {failures}")
        return inbox, results, approved, hook_runs
    finally:
        provider.close()


def inbox_evidence(inbox, results):
    live, closed = inbox.evidence("live", results), inbox.evidence("closed", results)
    assert_delivered(live)
    assert_not_delivered(closed)
    require(fails(assert_delivered, closed), "the delivery assertion passed for the closed request")
    require(fails(assert_not_delivered, live), "the not-delivered assertion passed for the handled request")
    return dict(delivered=live, closed_window=closed, controls=dict(delivered_rejects_closed=True,
                                                                    not_delivered_rejects_handled=True))


# Item 4, claimed lease: a request the session has claimed, whose lease then
# expires. The fixture expires exactly that one claim in its own disposable
# database, through the host's SQL helper, as check_agent_coordination does.

LEASED = "Plugin delivery fixture: this request's lease expires after it is claimed."
UUID_TEXT = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")


def expire_claim(fixture, event_id):
    """Move one claimed delivery's lease into the past: only a leased
    delivery of this run's own synthetic event, in this fixture's database."""
    require(UUID_TEXT.fullmatch(event_id or ""), f"not an event UUID: {event_id}")
    rows = fixture.host.sql(
        "UPDATE cairn.agent_delivery d SET lease_until=clock_timestamp()-interval '1 second' "
        "FROM cairn.agent_event e WHERE e.event_id=d.event_id AND d.state='leased' "
        f"AND e.event_id='{event_id}' AND e.repo='{fixture.repo}' RETURNING d.delivery_id")
    lines = rows.splitlines()
    require(len(lines) == 2 and UUID_TEXT.fullmatch(lines[0]) and lines[1] == "UPDATE 1",
            f"expired {rows!r} for {event_id}")
    return lines[0]


class LeaseInbox(Inbox):
    """late: read the source, expire the lease, then finish. stale: expire
    the lease as soon as the request is delivered, renew that exact claim
    with the session's credentials, and end the turn without acting."""

    def __init__(self, fixture, account, install_id, mode):
        super().__init__(fixture, account, install_id)
        self.mode, self.expired, self.after = mode, None, []

    def publish(self):
        target = self.session()
        source = self.f.host.agent("sender", "create", dict(request_id=str(uuid.uuid4()), draft=dict(
            kind="note", body=LEASED, scope=dict(repo=self.f.repo, task_id="*", run_id="*"),
            claim_type="self", sensitivity="shareable")))
        event = self.f.host.agent("sender", "event-publish", dict(
            request_id=str(uuid.uuid4()), kind="request", ref=dict(record_id=source["record_id"], version=source["version"]),
            destination=dict(type="agent", name=target["inbox"])))
        self.sent["lease"] = dict(event, source=source)

    def step(self, text, results):
        with self.lock:
            self.texts.append(text)
        if self.publish_once():
            return "end", None
        path, context = self.context("lease")
        if path is None or str(path) not in text:
            return "end", None
        if self.expired is not None:
            # Every request after the expiry: how often it names the context.
            self.after.append(text.count(str(path)))
        if self.mode == "stale":
            if self.expired is None:
                self.expired = dict(delivery=expire_claim(self.f, context["event_id"]), mentions=text.count(str(path)))
                self.expired["renewal"] = self.renew(context)
            return "end", None
        if "source" not in results:
            return "read", "printf %s " + shlex.quote(json.dumps(context["read_input"])) + " | " + shlex.join(context["read"])
        if "completion" not in results:
            if self.expired is None:
                self.expired = dict(delivery=expire_claim(self.f, context["event_id"]), mentions=text.count(str(path)))
            return "complete", "printf %s " + shlex.quote(RESULT) + " | " + shlex.join(context["finish_reply"])
        self.done.set()
        return "final", None

    def renew(self, context):
        """Renew exactly this claim with the session's own credentials, as
        the hook would: an expired lease must be refused."""
        refused = self.f.host.agent(self.account.client, "event-renew", dict(
            delivery_id=context["delivery_id"], lease_id=context["lease_id"], lease_seconds=60),
            session=dict(agent_id=context["agent_id"], execution_id=context["execution_id"]), expected=None)
        return dict(status=refused.get("status"), message=(refused.get("message") or "")[:200])

    def lease_evidence(self, results):
        event = self.sent["lease"]["event_id"]
        delivery = (self.f.host.agent("sender", "event-status", args=(event,)).get("deliveries") or [{}])[0]
        path, context = self.context("lease")
        contexts = [p for p in (self.state_dir / "inbox").glob("*.json")
                    if p == path or json.loads(p.read_text()).get("event_id") == event]
        finished = {}
        if "completion" in results:
            finished = (_successful_response(results["completion"]) or {}).get("data") or {}
        expired = self.expired or {}
        return dict(mode=self.mode, expired=bool(expired) and expired["delivery"] == (context or {}).get("delivery_id"),
                    expired_delivery=expired.get("delivery"), renewal=expired.get("renewal"),
                    state=delivery.get("state"), attempts=delivery.get("attempts"), late=delivery.get("late"),
                    code=delivery.get("code"), contexts=len(contexts), mentions_after_expiry=self.after,
                    completion_committed=bool(finished.get("completion_committed")),
                    reply_committed=bool(finished.get("reply_committed")))


def assert_late_completion(seen):
    """Completed after its lease expired, while the session's own attempt
    still held it: handled once, marked late, one attempt, one context."""
    require(seen["expired"] and seen["completion_committed"] and seen["reply_committed"],
            f"late completion not committed: {seen}")
    require(seen["state"] == "handled" and seen["late"] is True and seen["attempts"] == 1 and seen["contexts"] == 1,
            f"late completion: {seen}")


def assert_stale_not_redelivered(seen):
    """Expired before any action: renewing that exact claim with the
    session's credentials is refused STALE_LEASE, nothing is completed late,
    and the request is neither claimed again nor shown to the model again."""
    require(seen["expired"] and not seen["completion_committed"] and not seen["late"], f"stale claim: {seen}")
    require((seen.get("renewal") or {}).get("status") == "STALE_LEASE", f"renewal not refused STALE_LEASE: {seen}")
    require(seen["state"] != "handled" and seen["attempts"] == 1 and seen["contexts"] == 1,
            f"stale claim was handled or claimed again: {seen}")
    require(all(n <= seen.get("mentions_at_expiry", 1) for n in seen["mentions_after_expiry"]),
            f"the request was shown again after its lease expired: {seen}")


def claimed_lease(fixture, client, binary):
    out = {}
    for mode in ("late", "stale"):
        def make(fixture, account, install_id, mode=mode):
            return LeaseInbox(fixture, account, install_id, mode)
        if client == "claude":
            account = Account(fixture, "claude", binary, "lease-" + mode)
            inbox = make(fixture, account, account.install()["id"])
            results = claude_session(fixture, account, inbox)
        else:
            inbox, results, _, hook_runs = codex_session(fixture, binary, "lease-" + mode, make)
        seen = inbox.lease_evidence(results)
        seen["mentions_at_expiry"] = (inbox.expired or {}).get("mentions", 0)
        if client == "codex":
            seen["hook_runs"] = hook_runs
        out[mode] = seen
    assert_late_completion(out["late"])
    assert_stale_not_redelivered(out["stale"])
    require(fails(assert_late_completion, out["stale"]), "the late-completion check passed for the stale claim")
    require(fails(assert_stale_not_redelivered, out["late"]), "the stale check passed for the late completion")
    return out


# Item 8: switch from an older route and undo it.

def old_route(fixture, account):
    """Set up the route that predates the plugin, with the client's or
    Cairn's own tool. Returns the files that undo must restore."""
    host = fixture.host
    token = host.home / "event-profiles" / (fixture.profile(account.client) + ".token")
    if account.client == "codex":
        config = account.account / "config.toml"
        config.write_text("# Existing Codex settings\nmodel = \"fixture\"\n")
        config.chmod(0o600)
        preview, _ = account.cairn("connect", "preview", "--client", "codex", "--home", str(account.account),
                                   "--profile", fixture.profile("codex"), "--collection", fixture.repo)
        plan = preview["data"]["plan"]["plan_id"]
        state = str(host.home / "connect")
        account.cairn("connect", "apply", "--state-dir", state, "--plan", plan)
        return [config]
    server = dict(command=str(fixture.binary), args=["mcp", "--socket", str(host.socket), "--token-file", str(token),
                                                     "--repo", fixture.repo, "--task", "connect", "--run", "claude",
                                                     "--client-harness", "claude"])
    proc = subprocess.run([account.binary, "mcp", "add-json", "--scope", "user", "cairn", json.dumps(server)],
                          cwd=account.work, env=account.env, capture_output=True, text=True, timeout=120)
    require(proc.returncode == 0, f"claude mcp add-json: {proc.stdout} {proc.stderr}")
    return [account.account / ".claude.json", account.account / "settings.json"]


def route_entry(client, files):
    """The old route's own entry: mcpServers.cairn in .claude.json, or
    mcp_servers.cairn in config.toml. None when absent."""
    path = Path(files[0])
    if not path.exists():
        return None
    if client == "claude":
        return (json.loads(path.read_bytes()).get("mcpServers") or {}).get("cairn")
    return (tomllib.loads(path.read_text()).get("mcp_servers") or {}).get("cairn")


def migration(fixture, client, binary):
    account = Account(fixture, client, binary, "migration")
    files = old_route(fixture, account)
    old = snapshot(files)
    entry = route_entry(account.client, files)
    require(entry, f"old route entry not written: {list(old)}")
    installed = account.install()
    install_id = installed["id"]
    status = account.status(install_id)
    require(status.get("state") == "pending" and status.get("legacy"), f"{client} migration not pending: {status}")
    # The client's own plugin command may write its settings while pending;
    # the old route itself must still be there.
    require(route_entry(account.client, files) == entry, "a pending install changed the old route entry")
    pending = snapshot(files)
    out = dict(old_files=[str(p) for p in files],
               pending=dict(state="pending", legacy=status.get("legacy"),
                            files_changed=sorted(p for p in old if pending[p] != old[p])))
    if client == "codex":
        refused, _ = account.cairn("plugin", "switch", "codex", "--home", str(account.account), expected_ok=False)
        message = (refused or {}).get("message") or ""
        require(refused and not refused.get("ok") and "approv" in message.lower(),
                f"switch before approval was not refused for approval: {refused}")
        require(account.status(install_id).get("state") == "pending", "a refused switch changed the record")
        out["switch_before_approval"] = dict(refused=True, message=message[:300])
        out["approved_hooks"] = codex_approve(account, install_id)
    switched, _ = account.cairn("plugin", "switch", client, "--home", str(account.account))
    require(switched["data"].get("state") == "active" and not switched["data"].get("legacy"), f"switch: {switched['data']}")
    after = snapshot(files)
    require(route_entry(account.client, files) is None, "switch left the old route entry in place")
    out["switch"] = dict(state="active", old_route_removed=True)
    account.cairn("plugin", "undo", client, "--home", str(account.account))
    restored = snapshot(files)
    assert_identical(old, restored)
    changed = {p: (v or b"") + b"\n" for p, v in old.items()}
    require(fails(assert_identical, old, changed), "the byte comparison passed for a changed file")
    require(fails(assert_identical, old, after), "the byte comparison passed for the switched files")
    undone = account.status(install_id).get("state")
    require(undone == "off", f"status after undo: {undone}")
    require(route_entry(account.client, files) == entry, "undo did not restore the old route entry")
    out["undo"] = dict(byte_identical=True, state=undone, route_entry_restored=True)
    out["controls"] = dict(identical_rejects_changed_byte=True, identical_rejects_switched_files=True)
    return out


def run_delivery_and_migration(fixture, client, binary):
    """Evidence for design items 4 and 8 for one client. Raises
    AssertionError when an item fails; returns a dict otherwise."""
    require(client in ("claude", "codex"), f"unsupported client {client}")
    started = time.monotonic()
    out = {}
    out["4_inbox"] = (claude_inbox if client == "claude" else codex_inbox)(fixture, binary)
    out["4_claimed_lease"] = claimed_lease(fixture, client, binary)
    out["8_switch_undo"] = migration(fixture, client, binary)
    out["seconds"] = round(time.monotonic() - started, 1)
    return out
