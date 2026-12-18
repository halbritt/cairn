"""Qualify the Plant HTTP and browser surfaces against a disposable PostgreSQL store."""

from datetime import datetime, timedelta, timezone
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import time
import uuid

from disposable_host import OwnedCluster
from playwright.sync_api import sync_playwright

ROOT = Path(__file__).resolve().parents[1]
TOKEN = "0123456789abcdef0123456789abcdef0123456789abcdef"
REPO = "fixture:plant"


def run(argv, **kwargs):
    return subprocess.run(
        argv, check=True, capture_output=True, text=True, **kwargs
    ).stdout.strip()


def uid():
    return str(uuid.uuid4())


class Seed:
    def __init__(self, cluster, directory, mix):
        self.cluster = cluster
        self.directory = directory
        self.mix = mix
        self.dsn = cluster.create_database("plant")
        self.env = dict(
            os.environ, CAIRN_DATABASE_URL=self.dsn, CAIRN_TEST_DATABASE_URL=self.dsn
        )

    def sql(self, sql):
        ret = subprocess.run(
            [
                self.cluster.pg_bin / "psql",
                "-XqAt",
                "-v",
                "ON_ERROR_STOP=1",
                "-d",
                self.dsn,
            ],
            input=sql,
            capture_output=True,
            text=True,
        )
        if ret.returncode:
            raise RuntimeError(ret.stderr[:1200])
        return ret.stdout.strip()

    def build(self):
        run(["go", "run", "./cmd/cairn", "migrate"], env=self.env, cwd=ROOT)
        record = json.loads((ROOT / "fixtures/note.json").read_text())
        record["draft"]["scope"]["repo"] = REPO
        record["draft"]["body"] = (
            "PRIVATE-MESSAGE-BODY PRIVATE-COUNCIL-BODY\n\n"
            '```board-card\n{"title":"PRIVATE-BOARD-CARD","ttl":86400}\n```'
        )
        run(
            ["go", "run", "./cmd/cairn", "create"],
            env=self.env,
            input=json.dumps(record),
            cwd=ROOT,
        )
        data = json.loads(
            run(
                [
                    "node",
                    "-e",
                    """global.window={};
            require("./tests/fixtures/swarm_ui/data.js");
            console.log(JSON.stringify(window.SFU.build("hundred")))""",
                ],
                cwd=ROOT,
            )
        )
        agents = data["stations"]
        self.host_facts = {"Panes": {}, "PaneIDs": {}, "Helpers": {}}
        ids = {a["id"]: uid() for a in agents}
        executions = {a["id"]: uid() for a in agents}
        root = next(
            line["root"] for line in data["lines"] if line["kind"] == "campaign"
        )
        records = []
        for a in agents:
            key = a["id"]
            self.host_facts["Panes"][ids[key]] = {
                "agent_status": {"needs": "blocked", "finished": "done"}.get(
                    a["state"], a["state"]
                ),
                "terminal_title": "PRIVATE-PANE-TITLE",
            }
            if a.get("countedHelper"):
                self.host_facts["Helpers"][ids[key]] = executions[key]
            records.append(
                dict(
                    id=ids[key],
                    execution=executions[key],
                    key=key,
                    project=a["project"] or "",
                    harness="agy" if a.get("countedHelper") else a["harness"],
                    state=a["state"],
                    campaigns=[m["name"] for m in a["campaigns"]],
                    binding="bind-" + a["account"] if a.get("account") else "seed",
                )
            )
        # One pane has an address, so the directory shows a named and a missing pane.
        self.host_facts["PaneIDs"][records[0]["id"]] = "w7:p3"
        for session in records[1:3]:
            self.host_facts["PaneIDs"][session["id"]] = "w7:p4"
        self.directory.joinpath("panes.json").write_text(json.dumps(self.host_facts))
        measured = datetime.now(timezone.utc) - timedelta(minutes=10)
        windows = {}
        for key, percent in zip(ids.values(), [91, 107, 96, 90, 92, 90, 89, 50, 49, 75, 92, -1]):
            stamp = measured - timedelta(days=3) if len(windows) == 10 else measured
            windows[key] = dict(used_tokens=percent, window_tokens=100,
                                measured_at=stamp.isoformat(), compactions=2,
                                model="PRIVATE-WINDOW-MODEL")
        self.directory.joinpath("windows.json").write_text(json.dumps(windows))
        self.write_host_services()
        generation = int(
            self.sql(
                "select generation from cairn.retrieval_generation where singleton"
            )
        )
        _, digest, failed = self.mix
        ndigest = round(2000 * digest / sum(self.mix))
        nfailed = round(2000 * failed / sum(self.mix))
        rows = json.dumps(records).replace("'", "''")
        self.sql(f"""CREATE EXTENSION pg_stat_statements; CREATE EXTENSION pg_stat_kcache;
          CREATE ROLE plant_reader LOGIN; GRANT USAGE ON SCHEMA cairn TO plant_reader;
          GRANT SELECT ON ALL TABLES IN SCHEMA cairn, public TO plant_reader;
          CREATE TABLE fixture_station AS SELECT * FROM jsonb_to_recordset('{rows}'::jsonb)
            AS x(id uuid,execution uuid,key text,project text,harness text,state text,campaigns jsonb,binding text);
          INSERT INTO cairn.agent_session(agent_id,execution_id,repo,owner,binding,native_session_id,visibility,
                                         database_generation,metadata,expires_at)
          SELECT id,execution,'fixture:plant','fixture',binding,key,'hosted',{generation},
            jsonb_build_object('project',project,'state',case when state='working' then 'busy' else 'idle' end,
              'harness',harness,'task_summary','PRIVATE-TASK-MARKER','prompt','PRIVATE-PROMPT','helper_task','PRIVATE-HELPER'),now()+interval '1 day' FROM fixture_station;
          INSERT INTO cairn.agent_team_campaign(repo,campaign,root_agent,created_at)
          SELECT 'fixture:plant',name,'agent/{ids[root]}',now()-age*interval '1 hour' FROM
            (VALUES ('billing-export',1),('search-rework',2),('docs-refresh',3)) c(name,age);
          INSERT INTO cairn.agent_team_member(repo,campaign,member,lead,role,assigned_by)
          SELECT 'fixture:plant',name,'agent/'||id,'fixture:lead','worker','fixture'
          FROM fixture_station CROSS JOIN jsonb_array_elements_text(campaigns) name;
          INSERT INTO cairn.campaign_ledger_item(repo,campaign,kind,item_key,owner,status,summary,updated_by)
          SELECT 'fixture:plant','search-rework',case when i<=4 then 'decision' else 'assignment' end,
            'seed-'||i,case when i<=4 then 'agent/{ids[root]}' else 'fixture' end,case when i<=3 then 'open' when i=4 then 'settled' else 'completed' end,case when i<=3 then 'Decide <cutover> '||i else 'PRIVATE-LEDGER' end,'fixture'
            FROM generate_series(1,500) i;
          CREATE TABLE fixture_del AS SELECT i,gen_random_uuid() event,gen_random_uuid() delivery,
            gen_random_uuid() attempt,id agent,execution FROM generate_series(1,{6400 + nfailed}) i
            JOIN (SELECT id,execution,row_number() over(order by (state='stalled') desc,key) n FROM fixture_station
              WHERE state IN ('working','stalled','needs')) a ON a.n=1+mod(i,8);
          INSERT INTO cairn.agent_event(event_id,repo,publisher,kind,record_id,version,sensitivity,destination_type,destination_name)
          SELECT event,'fixture:plant','fixture','notice',r.record_id,r.version,'shareable','agent','agent/'||agent
            FROM fixture_del CROSS JOIN (SELECT record_id,version FROM cairn.record_version WHERE repo='fixture:plant' LIMIT 1) r;
          INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer,state,available_at,completed_at,code)
          SELECT delivery,event,'agent/'||agent,CASE WHEN i<=2000 THEN 'pending' WHEN i<=6400 THEN 'handled' ELSE 'failed' END,
            now()-interval '1 minute',CASE WHEN i>2000 THEN now()-interval '1 day' END,
            CASE WHEN i>6400 THEN 'processing_failed' ELSE '' END FROM fixture_del;
          ANALYZE;""")
        self.sql("""UPDATE cairn.campaign_ledger_item SET created_at=now()-interval '3 days' WHERE kind='decision';
            UPDATE cairn.agent_event e SET publisher='agent/'||f.agent,kind='request',destination_type='topic',
              destination_name='agent-board',summary='PRIVATE-BOARD-CARD'
              FROM fixture_del f WHERE f.i=2001 AND f.event=e.event_id;
            UPDATE cairn.agent_delivery d SET completed_at=now()-interval '3 hours' FROM fixture_del f
              WHERE f.delivery=d.delivery_id AND f.i BETWEEN 6401 AND 6406;""")
        # Handling a delivery does not answer its request. These six historical
        # pairs precede the new owner's request, with a deterministic order.
        self.sql(f"""UPDATE cairn.agent_event e SET publisher=CASE WHEN f.i>=2006 THEN 'fixture-archived' ELSE 'agent/{ids[root]}' END,kind='request',
            created_at=now()-(f.i-2000)*interval '1 hour'
            FROM fixture_del f WHERE e.event_id=f.event AND f.i BETWEEN 2002 AND 2007;""")
        # Older waiting deliveries expose stalled agents without marking every member stalled.
        self.sql("""UPDATE cairn.agent_delivery d SET available_at=now()-interval '2 days'
            FROM fixture_station a WHERE a.state='stalled' AND d.consumer='agent/'||a.id AND d.state='pending';""")
        self.sql(f"""INSERT INTO cairn.agent_session_attempt(attempt_id,agent_id,execution_id,owner,delivery_id,
                       lease_id,repo,admission_kind,created_at,finished_at,reason)
          SELECT attempt,agent,execution,'fixture',delivery,gen_random_uuid(),'fixture:plant',
            CASE WHEN i<={ndigest} THEN 'digest' ELSE 'ordinary' END,now()-interval '4 days',
            now()-interval '3 days',CASE WHEN i>6400 THEN 'failed' ELSE 'finished' END
            FROM fixture_del WHERE i<={2000 - nfailed} OR i>6400;
          INSERT INTO cairn.agent_session_digest_item(attempt_id,ordinal,delivery_id,lease_id)
            SELECT attempt,1,delivery,gen_random_uuid() FROM fixture_del WHERE i<={ndigest};
          ANALYZE;""")
        self.sql(f"""UPDATE cairn.agent_event e SET publisher='agent/'||f.agent,kind='request',
            destination_name='fixture-plant',summary='PRIVATE-BOARD-CARD'
            FROM fixture_del f WHERE f.i=2000 AND f.event=e.event_id;
            UPDATE cairn.agent_delivery d SET consumer='fixture-plant' FROM fixture_del f WHERE f.i=2000 AND d.delivery_id=f.delivery;
            INSERT INTO cairn.agent_wait(wait_uuid,collection,owner_principal,owner_agent_uuid,creation_execution_uuid,
                registration_destination,sensitivity_ceiling,profile_binding_id,predicate_kind,dependency_event_uuid,deadline,
                generation,reserved_notice_event_uuid,reserved_source_record_uuid)
            SELECT gen_random_uuid(),'fixture:plant','agent/'||agent,agent,execution,'{{}}','shareable','seed',
                   'request_response',event,now()+interval '1 day',{generation},gen_random_uuid(),gen_random_uuid()
            FROM fixture_del WHERE i=2000;""")
        # Keep the 2,000 pending deliveries, including five to stopped or expired
        # recipients. Only two belong to an active campaign member.
        self.sql("""INSERT INTO cairn.agent_session(agent_id,execution_id,repo,owner,binding,native_session_id,
                visibility,database_generation,metadata,stopped,expires_at)
            SELECT gen_random_uuid(),gen_random_uuid(),'fixture:plant','fixture','history',name,'hosted',
                (SELECT generation FROM cairn.retrieval_generation WHERE singleton),
                jsonb_build_object('project',project),stopped,
                now()+CASE WHEN stopped THEN interval '1 day' ELSE interval '-1 day' END
            FROM (VALUES ('past-member-stop','kestrel',true),('past-member-expire','',false),
                ('past-project','kestrel',true),('past-only','archived',false),('past-none','',true))
                seed(name,project,stopped);
            INSERT INTO cairn.agent_team_member(repo,campaign,member,lead,role,assigned_by,active)
            SELECT repo,'docs-refresh','agent/'||agent_id,'fixture:lead','worker','fixture',
                native_session_id LIKE 'past-member-%' FROM cairn.agent_session
            WHERE native_session_id LIKE 'past-%';
            UPDATE cairn.agent_delivery d SET consumer='agent/'||s.agent_id,
                available_at=now()-interval '5 days'
            FROM fixture_del f, cairn.agent_session s,
                (VALUES (1995,'past-member-stop'),(1996,'past-member-expire'),(1997,'past-project'),
                    (1998,'past-only'),(1999,'past-none')) dest(i,name)
            WHERE f.i=dest.i AND d.delivery_id=f.delivery AND s.native_session_id=dest.name;
            ANALYZE;""")
        attempt_counts = self.sql("""SELECT count(*) filter(where a.admission_kind='ordinary' and d.state<>'failed'),
            count(*) filter(where a.admission_kind='digest' and d.state<>'failed'),
            count(*) filter(where d.state='failed') FROM cairn.agent_session_attempt a
            JOIN cairn.agent_delivery d USING(delivery_id)""")
        assert attempt_counts == f"{2000 - ndigest - nfailed}|{ndigest}|{nfailed}"
        print(
            "Seed attempts direct/digest/failed",
            2000 - ndigest - nfailed,
            ndigest,
            nfailed,
            flush=True,
        )
        assert (
            self.sql(
                "select state||':'||count(*) from cairn.agent_delivery group by state order by state"
            )
            == f"failed:{nfailed}\nhandled:4400\npending:2000"
        )

        # A delivery's summary and body are separate fields on separate reads.
        record["request_id"] = uid()
        record["draft"]["body"] = "The selected delivery's message body."
        run(["go", "run", "./cmd/cairn", "create"], env=self.env, input=json.dumps(record), cwd=ROOT)
        self.sql("""UPDATE cairn.agent_event e SET record_id=v.record_id,version=v.version,summary=CASE WHEN f.i=2000 THEN 'A separate inbox summary' END
            FROM cairn.record_version v,fixture_del f WHERE e.event_id=f.event AND f.i IN(1995,2000)
            AND v.repo='fixture:plant' AND v.body='The selected delivery''s message body.'""")

    # The two usage services of the host are invented. A time is written as
    # "@-240" or "@+3600": seconds before or after the moment of the read.
    def write_host_services(self):
        def window(seconds, left, resets, **more):
            return dict(
                window_id="PRIVATE-WINDOW-ID",
                duration_seconds=seconds,
                remaining_percent=left,
                value_state="observed",
                resets_at=resets,
                reset_state="scheduled",
                freshness="fresh",
                applicability=more.get(
                    "applicability", dict(state="unknown", kind="unknown", ids=[])
                ),
            )

        def account(name, age, *windows, freshness="fresh"):
            return dict(
                account_id=name,
                source_id="PRIVATE-QUOTA-SOURCE",
                plan="PRIVATE-QUOTA-PLAN",
                freshness=freshness,
                observed_at=f"@-{age}",
                windows=list(windows),
            )

        pool = dict(state="known", kind="provider_pool", ids=["demo:weekly"])
        usage = dict(
            schema="agent-usage-quota-observations/1",
            purpose="observational_only",
            stale_after_seconds=600,
            accounts=[
                account(
                    "claude-a",
                    120,
                    window(604800, 62, "@+273600", applicability=pool),
                    window(18000, 16, "@+7800"),
                ),
                # The service sends no row for claude-b.
                account("codex-a", 180, window(604800, 48.4, "@+104400")),
                account("codex-b", 240, window(604800, 12, "@+446400")),
                account(
                    "agy-a",
                    240,
                    window(None, 39, "@+144000"),
                    window(None, 99, None),
                ),
                # Values that cannot be true, and a reading from before the
                # reset of its window.
                account(
                    "agy-b",
                    240,
                    window(86400, 104, "@+50400"),
                    window(604800, -3, "@+432000"),
                    window(18000, 4, "@-2160"),
                ),
                account(
                    "codex-c",
                    691200,
                    window(2592000, 100, "@+1814400"),
                    freshness="stale",
                ),
            ],
        )
        self.usage = usage
        (self.directory / "quota.json").write_text(json.dumps(usage))
        self.tokens = dict(
            schema_version="token-dashboard.daily-burn.v1",
            generated_at="@-200",
            timezone="Etc/UTC",
            source_roots=["PRIVATE-TOKEN-ROOT"],
            days=[
                dict(date="2020-01-01", total_tokens=5, fidelities=["exact"]),
                dict(
                    date="@day",
                    total_tokens=459000000,
                    fidelities=["exact", "scraped"],
                    coverage_status="live",
                    evidence=[dict(note="PRIVATE-TOKEN-EVIDENCE")],
                    drivers=[dict(driver="PRIVATE-TOKEN-DRIVER", total_tokens=1)],
                ),
            ],
        )
        (self.directory / "tokens.json").write_text(json.dumps(self.tokens))
        names = [("Claude A", "claude-a", "claude"), ("Claude B", "claude-b", "claude"),
                 ("Codex A", "codex-a", "codex"), ("Codex B", "codex-b", "codex"), ("Agy A", "agy-a", "agy")]
        (self.directory / "subscriptions.json").write_text(json.dumps(dict(
            schema="cairn.swarm-subscriptions/1",
            subscriptions=[dict(name=n, account=a, harness=h, bindings=["bind-" + a]) for n, a, h in names],
        )))

    def start(self):
        dsn = self.dsn
        env = dict(
            self.env,
            CAIRN_TEST_DATABASE_URL=dsn,
            CAIRN_DATABASE_URL=dsn,
            CAIRN_PLANT_FIXTURE_DIR=str(self.directory),
        )
        log = (self.directory / "host.log").open("w")
        self.host = subprocess.Popen(
            [
                "go",
                "test",
                "./cmd/cairn",
                "-run",
                "^TestPlantBrowserHost$",
                "-count=1",
                "-timeout=45m",
            ],
            env=env,
            cwd=ROOT,
            stdout=log,
            stderr=log,
        )
        log.close()
        end = time.monotonic() + 80
        while time.monotonic() < end:
            if self.host.poll() is not None:
                raise RuntimeError((self.directory / "host.log").read_text()[-800:])
            address = self.directory / "address"
            if address.exists():
                return address.read_text()
            time.sleep(0.1)
        raise RuntimeError("Fixture did not publish its address")


# An agent label is shown as a link to that agent, or inside a link, a
# control or the heading of the agent's own screen.
UNLINKED_AGENTS = """() => {
  const out = [];
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const el = n.parentElement;
    if (!el.checkVisibility() || el.closest('a,button,input,textarea,select,label,summary,h1,[data-no-agent-link]')) continue;
    for (const id of n.textContent.match(/agent-[1-9][0-9]*/g) || []) out.push(id + ' in ' + n.textContent.trim().slice(0, 60));
  }
  return out;
}"""


def unlinked_agents(page):
    return page.evaluate(UNLINKED_AGENTS)


def inspect_browser(seed, url, pw, details=True):
    browser = pw.chromium.launch()
    try:
        ctx = browser.new_context(viewport={"width": 1280, "height": 800})
        page = ctx.new_page()
        unexpected = []

        def allow(route):
            if route.request.url.startswith(url + "/"):
                route.continue_()
            else:
                unexpected.append(route.request.url)
                route.abort()

        ctx.add_cookies(
            [dict(name="plant-fixture-client", value="layout-browser", url=url)]
        )
        cdp = ctx.new_cdp_session(page)
        cdp.send("Network.enable")
        frames = []
        cdp.on(
            "Network.eventSourceMessageReceived",
            lambda e: frames.append((e["eventName"], e["data"])),
        )
        ctx.route("**/*", allow)
        response = page.goto(url + "/#token=" + TOKEN)
        assert response.headers["referrer-policy"] == "no-referrer"
        assert "default-src 'self'" in response.headers["content-security-policy"]
        page.locator("html[data-store-ready=true]").wait_for()
        payload = page.request.get(url + "/api/swarm/plant").json()
        c = payload["census"]
        assert set(payload) == {"census", "tick"}
        assert set(c) <= {
            "total",
            "states",
            "lines",
            "panes",
            "helpers",
            "helpers_unknown",
            "capacity",
            "shift",
            "invalid",
            "needs",
            "quota",
        }
        # Plant gets the one usage measure and the state of its reader only.
        assert set(c["quota"]) <= {"source", "least"} and set(c["quota"]["source"]) <= {"status", "reason", "read", "failed"}
        assert set(c["quota"].get("least", {})) <= {"name", "window", "used", "left", "low"} and "read" not in c["quota"]["source"]
        assert set(payload["tick"]["quota"]) <= {"status", "reason", "read", "failed"} >= set(payload["tick"]["tokens"])
        attention = c["needs"]
        assert set(attention) <= {"count", "gates", "waiting", "standing", "oldest", "rows", "other_gates", "unanswered", "pairs", "list_version", "decisions", "commitments", "commitments_complete"}
        allowed_row = {"key", "alert_id", "kind", "group", "gate", "title", "line", "agent", "action", "url", "since", "waiting", "members", "withheld", "human_decision", "decision_owner", "work_owner", "objective", "consequence", "due_at"}
        assert all(set(r) <= allowed_row for r in attention["rows"])
        assert len(attention["rows"]) == 4 and attention["rows"][0]["kind"] == "Question"
        assert attention["gates"] == 1  # Three other open decisions belong to the campaign root.
        assert attention["unanswered"] == 7 and len(attention["pairs"]) == 5
        assert all(set(p) == {"sender", "recipient", "since"} for p in attention["pairs"])
        expected = seed.sql("""SELECT 'agent-'||s.ordinal FROM fixture_del f
            JOIN cairn.agent_session s ON s.agent_id=f.agent
            WHERE f.i BETWEEN 2002 AND 2005 ORDER BY f.i DESC""").splitlines()
        assert [p["recipient"] for p in attention["pairs"]] == [*expected, "You"]
        assert [p["since"] for p in attention["pairs"]] == sorted(p["since"] for p in attention["pairs"])
        assert page.get_by_role("heading", name="Unanswered requests (7 total)").is_visible()
        assert page.locator("#legend").get_by_text("4 agents awaiting input", exact=True).is_visible()
        # Focus that the owner moves off an agent link stays where it was put,
        # also when the page draws its rows again.
        link = page.locator("#view a[data-agent]").first
        link.focus()
        assert page.evaluate("document.activeElement.dataset.agent") == link.inner_text()
        page.mouse.click(2, 300)
        page.wait_for_timeout(2500)
        assert page.evaluate("document.activeElement === document.body"), page.evaluate("document.activeElement.outerHTML")
        # Both ends of a pair lead to the agent when they are agent labels.
        assert page.locator("#pair-rows a[href^='/agent/agent-']").count() >= 5
        assert unlinked_agents(page) == []
        for line in c["lines"]:
            assert set(line) <= {
                "id",
                "name",
                "kind",
                "withheld",
                "agents",
                "also",
                "offline",
                "context",
                "queue",
                "oldest",
                "idle",
                "headline",
                "brief_as_of",
                "active_assignments",
                "completed_assignments",
            }
            assert all(set(agent) == {"label", "state"} for agent in line["agents"])
            assert all(
                set(member) == {"label", "counted_in"}
                for member in line.get("also", [])
            )
        assert (
            c["total"]
            == sum(c["states"].values())
            == sum(len(line["agents"]) for line in c["lines"])
            == 100
        )
        assert c["states"] == {
            "working": 28,
            "needs you": 4,
            "idle": 58,
            "stalled": 3,
            "finished": 7,
        }, c["states"]
        assert (
            len(c["lines"]) == 13
            and c["helpers"] == 2
            and sum(len(line.get("also", [])) for line in c["lines"]) == 1
        )
        lines = {line["id"]: line for line in c["lines"]}
        docs = lines["campaign:docs-refresh"]
        assert (docs["offline"], docs["queue"], docs["idle"]) == (2, 2, False)
        assert (
            "+2 offline"
            in page.locator('[data-line="campaign:docs-refresh"]').inner_text()
        )
        assert "project:archived" not in lines
        for key in ("project:kestrel", "no-project"):
            line = lines[key]
            assert line["offline"] == line["queue"] == 0 and "oldest" not in line
            assert page.locator(f'[data-line="{key}"] .offline').count() == 0
        for width, height, decision_cap in [
            (1280, 800, 3),
            (390, 844, 2),
            (320, 568, 2),
        ]:
            page.set_viewport_size({"width": width, "height": height})

            page.wait_for_function(
                "n => document.querySelectorAll('#plant-need-rows .need-row').length === n",
                arg=min(decision_cap, len(attention["decisions"]["rows"] or [])),
            )

            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            assert page.locator("#plant-desk-hero").bounding_box()["y"] < height
            assert page.locator("#need-more").get_attribute("href") == "/needs"
            page.screenshot(path=str(seed.directory / f"seed-{width}.png"))
            for key in ["#total", "#bar", "#legend", "#lines"]:
                assert page.locator(key).is_visible(), key
            assert page.locator("#plant-attention").bounding_box()["y"] < page.locator("#total").bounding_box()["y"]
            assert page.evaluate(
                """()=>[...document.querySelectorAll('body *')].every(e=>!e.getClientRects().length||e.getBoundingClientRect().width<=innerWidth+1)"""
            )
            if width == 390:
                assert page.locator("#fresh").bounding_box()["height"] >= 44
                assert page.locator(".bottom a").first.bounding_box()["height"] >= 44
        assert (
            page.locator(
                "#lines .mark[tabindex],#lines .mark[title],#lines a .mark"
            ).count()
            == 0
        )
        assert (
            page.locator("h1").count() == 1
            and page.locator("header a[href='/']").count() == 1
        )
        assert page.locator("section:visible").evaluate_all(
            "sections => sections.every(s => s.querySelector('h2,h3,h4') || s.hasAttribute('aria-label'))"
        )
        text = page.locator("body").inner_text()
        assert all(
            marker not in text + json.dumps(payload)
            for marker in ["PRIVATE-TASK", "PRIVATE-PANE", "PRIVATE-LEDGER", TOKEN]
        )
        assert not unexpected
        page.locator("#fresh").click()
        page.keyboard.press("Escape")
        assert page.locator("#fresh").evaluate("el=>el===document.activeElement")
        for mode, sel in [
            ("duplicate", "#total:text-matches('Census not valid')"),
            ("panes", "#pane-note:text-matches('Pane state unavailable')"),
            ("store", "html[data-store-ready=false]"),
            ("", "html[data-store-ready=true]"),
        ]:
            (seed.directory / "mode").write_text(mode)
            page.locator(sel).wait_for(timeout=20000)
            if mode == "duplicate":
                text = page.locator("#total").inner_text()
                assert re.search(r"last good count: 100 agents at \d", text), text
                assert "agents online" not in text and "time unknown" not in text
                invalid = page.request.get(url + "/api/swarm/plant").json()["census"]
                assert (
                    invalid["invalid"]
                    and "total" not in invalid
                    and "states" not in invalid
                )
                assert (
                    page.locator("#bar").is_hidden()
                    and page.locator("#lines a").count() > 0
                )
            if mode == "panes":
                assert "finished" not in page.locator("#legend").inner_text()
        if details:
            inspect_shared_screens(ctx, url)
            inspect_capacity(seed, page, url)
            inspect_quota(seed, page, url)
            inspect_directory(seed, page, url)
            inspect_line(seed, page.context, url)
        inspect_factory_needs(seed, page, url, c["needs"])
        if details:
            inspect_details(seed, page, url, c, frames)
            inspect_station(seed, ctx, url)
            inspect_shift(seed, ctx, url)
            inspect_stalled_request(seed, page, url)
            inspect_turn_and_stalled_agents(seed, page, url)
        if details:
            inspect_desk_transitions(browser, url)
        assert not unexpected
    finally:
        browser.close()


def inspect_desk_transitions(browser, url):
    """Exercise browser-only changes with deterministic authorized API responses."""
    context = browser.new_context(viewport={"width": 390, "height": 844}, timezone_id="UTC")
    context.add_init_script("""
      class DeskStream extends EventTarget {
        constructor() { super(); window.deskStream = this; }
        close() {}
        send(type, data) {
          this.dispatchEvent(new MessageEvent(type, {data: JSON.stringify(data), lastEventId: 'fixture/1'}));
        }
      }
      window.EventSource = DeskStream;
    """)
    now = datetime.now(timezone.utc)
    future = (now + timedelta(hours=2)).isoformat()
    rows = [
        {
            "key": "sent:fixture" if i == 0 else f"decision:{i}",
            "kind": "Sent to you" if i == 0 else "Decision",
            "title": f"Review responsibility {i + 1}",
            "objective": "Release" if i == 0 else "Reporting",
            "work_owner": "Mira" if i == 0 else "Sam",
            "decision_owner": "You",
            "human_decision": True,
            "due_at": future,
        }
        for i in range(7)
    ]
    issue = {
        "key": rows[0]["key"], "issue_id": "issue-1", "revision": 1, "state": "open",
        "artifact": "Candidate A", "artifact_revision": "manifest-v3",
        "condition": "Independent manifest includes segment 17",
        "additional_conditions": ["The gap disclosure is visible"],
        "operation": "Hold release", "verifier": "Nia", "executor": "Mira",
        "coverage": "complete",
        "request": {"event_id": "e1", "record": {"record_id": "r1", "version": 3}, "kind": "request"},
        "members": [],
    }
    posts = []
    context.route("**/api/swarm/needs/detail?**", lambda route: route.fulfill(json={
        "row": {**rows[0], "agent": "Mira"}, "text": "Reply to the release request.",
        "reply": {"reason": "Already replied"} if issue["state"] == "executed" else {}, "head": True,
    }))
    context.route("**/api/swarm/issue-evidence?**", lambda route: route.fulfill(json=issue))
    context.route("**/api/swarm/issue-evidence", lambda route: route.fulfill(json={"issues": [issue]}))
    context.route("**/api/swarm/issue-evidence/source?**", lambda route: route.fulfill(json={"body": "Exact source version 3"}))

    def reply(route):
        posts.append(route.request.post_data_json)
        if len(posts) == 1:
            route.abort()
        else:
            route.fulfill(json={"replied": True})

    context.route("**/api/swarm/needs/reply", reply)
    page = context.new_page()
    failures = []
    page.on("pageerror", lambda error: failures.append(str(error)))

    def snapshot(scope, *, coverage="complete", store="live", empty=False):
        clock = datetime.now(timezone.utc).isoformat()
        active = [] if empty else rows
        needs = {
            "decisions": {"count": len(active), "coverage": coverage, "read_at": clock,
                "rows": (active[:3] if scope == "plant" else active),
                "scope": {"principal": "fixture", "collection": REPO, "generation": 1}},
            "commitments": [{"key": "export", "objective": "Export cutoff", "work_owner": "Sam", "due_at": future}],
            "current": active, "standing": [], "panes": "live", "list_version": "fixture-version",
            "unanswered": 1, "pairs": [{"sender": "agent-7", "recipient": "You", "since": clock}],
        }
        value = needs if scope == "needs" else {
            "needs": needs, "total": 2, "states": {"needs you": 1, "working": 1}, "panes": "live",
            "lines": [{"id": "project:fixture", "name": "Fixture", "agents": [
                {"label": "agent-1", "state": "needs you"}, {"label": "agent-2", "state": "working"},
            ]}],
        }
        page.evaluate("""({clock, scope, store, value}) => {
          const stream = window.deskStream;
          stream.send('hello', {stream:'desk-stream', scope, started: new Date(Date.parse(clock)-1000).toISOString()});
          stream.send('snapshot', value);
          stream.send('tick', {store, server_time: clock, pane_status:'live',
            db_observed_at: clock, panes_observed_at: clock});
        }""", {"clock": clock, "scope": scope, "store": store, "value": value})

    try:
        page.goto(url + "/needs#token=" + TOKEN)
        page.wait_for_function("() => !!window.deskStream")
        snapshot("needs")
        page.locator("#needs-title").get_by_text("7 decisions need you", exact=True).wait_for()
        page.get_by_role("button", name="Mark changes reviewed").click()
        rows[0]["due_at"] = (now + timedelta(hours=1)).isoformat()
        snapshot("needs")
        page.locator("#needs-return").get_by_text("Cutoff moved earlier", exact=False).wait_for()
        page.locator("#desk-filters input[name=q]").fill("responsibility 1")
        page.get_by_role("button", name="Apply filters").click()
        assert page.locator("#need-list a").all_text_contents() == [rows[0]["title"]]
        opener = page.locator("#need-list a")
        opener.click()
        assert "?q=responsibility+1&row=" in page.url
        page.get_by_role("button", name="Inspect exact request source").click()
        page.get_by_text("Exact source version 3").wait_for()
        page.go_back()
        assert "source=" not in page.url and "row=" in page.url
        page.locator("#desk-source-reader").wait_for(state="hidden")
        assert page.get_by_role("button", name="Inspect exact request source").evaluate("e => e === document.activeElement")
        assert "Exact source version 3" not in page.content()

        page.get_by_label("Revisit at (local time)").fill((now + timedelta(minutes=15)).strftime("%Y-%m-%dT%H:%M"))
        page.get_by_role("button", name="Defer on this device").click()
        page.get_by_role("button", name="Restore reminder").wait_for()
        assert page.locator("#needs-title").inner_text() == "7 decisions need you"
        assert "1 deferred" in page.locator("#desk-matches").inner_text()
        page.get_by_role("button", name="Restore reminder").click()

        issue.update(coverage="partial", revision=0, state="unknown")
        snapshot("needs")
        page.get_by_role("button", name="Read update").click()
        page.locator("#need-actions").get_by_text("issue evidence is incomplete", exact=False).wait_for()
        assert page.locator("#reply-request").is_disabled()
        assert page.locator("#ack-delivery").is_enabled()
        issue.update(coverage="complete", revision=1, state="open")
        snapshot("needs")
        page.get_by_role("button", name="Read update").click()
        page.locator("#reply-request:enabled").click()
        form = page.locator("#need-reply")
        form.get_by_label("Summary").fill("Hold A")
        form.get_by_label("Message").fill("Hold the release and request a manifest check.")
        form.get_by_role("button", name="Review instruction").click()
        confirm = page.locator("#desk-confirm-reply")
        confirm.wait_for()
        assert "manifest-v3" in form.inner_text()
        issue["revision"] = 2
        confirm.click()
        page.locator("#desk-reply-status").get_by_text("fresh review", exact=False).wait_for()
        assert not posts and confirm.is_disabled()
        form.get_by_role("button", name="Edit draft").click()
        assert form.get_by_label("Message").input_value() == "Hold the release and request a manifest check."
        form.get_by_role("button", name="Review instruction").click()
        confirm.wait_for()
        previewed_message = form.locator(".desk-reply-text").inner_text()
        confirm.click()
        page.get_by_role("button", name="Check instruction receipt").wait_for()
        issue["revision"] = 3
        page.locator("#close-detail").click()
        opener.click()
        page.get_by_role("button", name="Review unknown instruction receipt").click()
        page.get_by_role("button", name="Check instruction receipt").click()
        page.locator("#detail-notice").get_by_text("Instruction recorded", exact=False).wait_for()
        page.locator("#need-actions").get_by_text("Already replied", exact=False).wait_for()
        assert page.locator("#reply-request").is_disabled()
        assert len(posts) == 2 and posts[0] == posts[1], posts
        assert posts[0]["issue"] == {"issue_id": "issue-1", "revision": 2}
        message = posts[0]["body"]
        assert message == previewed_message
        assert all(text in message for text in (
            "Issue issue-1", "Candidate A · manifest-v3", "Operation Hold release",
            "Independent manifest includes segment 17", "The gap disclosure is visible", "Verifier Nia",
        )), message
        issue.update(state="executed", members=[{
            "event_id": "execution-7", "kind": "execution", "qualification": "qualified_execution",
        }])
        snapshot("needs")
        page.get_by_role("button", name="Read update").click()
        page.get_by_text("Prepare an investigation request", exact=True).click()
        page.get_by_text("Please check the result of execution execution-7", exact=False).wait_for()

        page.goto(url)
        page.wait_for_function("() => !!window.deskStream")
        snapshot("plant")
        assert page.locator("#plant-need-rows a").count() == 2
        skip = page.get_by_role("link", name="Skip to main content")
        skip.focus()
        skip.press("Enter")
        assert page.locator("#main").evaluate("e => e === document.activeElement")
        pair = page.locator("#pair-rows a")
        pair.focus()
        assert pair.evaluate("""e => {
          const b = e.getBoundingClientRect();
          return e.contains(document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2));
        }""")
        page.set_viewport_size({"width": 1280, "height": 800})
        page.wait_for_function("() => document.querySelectorAll('#plant-need-rows a').length === 3")
        assert "7 decisions" in page.locator("#need-more").inner_text()
        assert page.locator("#legend").get_by_text("1 agent awaiting input", exact=True).is_visible()
        assert page.locator("#legend .mark.working").evaluate(r"""mark => {
          const channels = getComputedStyle(mark).color.match(/\d+/g);
          return channels.length === 3 && channels.every(value => value === channels[0]);
        }""")
        snapshot("plant", coverage="partial", empty=True)
        page.locator("#need-figure").get_by_text("Decision coverage is incomplete", exact=True).wait_for()
        snapshot("plant", empty=True)
        page.locator("#need-figure").get_by_text("No decisions need you", exact=True).wait_for()
        page.evaluate("() => window.deskStream.onerror()")
        page.locator("#need-figure").get_by_text("Last known decisions", exact=True).wait_for()
        assert "Disconnected" in page.locator("#plant-desk-coverage").inner_text()
        assert page.locator("#plant-commitments h3").inner_text() == "Last known commitments"
        assert not failures, failures
    finally:
        context.close()


def inspect_shared_screens(context, url):
    paths = ("/", "/needs", "/line/campaign:search-rework", "/agent/agent-1", "/capacity", "/shift", "/agents")
    tabs = []
    try:
        for path in paths:
            tab = context.new_page()
            tabs.append(tab)
            tab.goto(url + path)
            tab.locator("#view:visible").wait_for()
            tab.locator("html[data-store-ready=true], #status:text-matches('Five other Swarm views')").first.wait_for()
        for tab in tabs:
            for width, height in ((390, 844), (320, 568)):
                tab.set_viewport_size({"width": width, "height": height})
                assert tab.evaluate("document.documentElement.scrollWidth <= innerWidth"), (tab.url, width)
                assert tab.locator(".bottom a:visible").count() == 6, tab.url
                assert tab.locator('.bottom a[href="/memories"]').is_visible(), tab.url
                boxes = [a.bounding_box() for a in tab.locator(".bottom a:visible").all()]
                assert len({round(b["y"] + b["height"] / 2) // 30 for b in boxes}) == 1, ("bottom navigation wraps", tab.url, width)
                assert unlinked_agents(tab) == [], tab.url
                assert tab.locator("a[href^='/classic']").count() == 0, tab.url
                fresh = tab.locator("#fresh")
                assert fresh.bounding_box()["height"] >= 44, tab.url
                fresh.focus()
                tab.keyboard.press("Enter")
                tab.locator("#sources:visible").wait_for()
                tab.keyboard.press("Escape")
                assert fresh.evaluate("e => e === document.activeElement"), tab.url
            stored = tab.evaluate("JSON.stringify([localStorage,sessionStorage])")
            assert all(value not in tab.url + stored for value in (TOKEN, "PRIVATE-", "Inspect the roof"))
        # The newest view can take a released stream and enable actions again.
        for tab in tabs[:-1]:
            tab.close()
        tabs[-1].locator("html[data-store-ready=true]").wait_for(timeout=20000)
    finally:
        for tab in tabs:
            tab.close()


def inspect_shift(seed, context, url):
    # Independent source rows, including retries of a reported hook. The
    # ledger already has completed assignments and a settled decision.
    seed.sql("""INSERT INTO cairn.agent_event(event_id,repo,publisher,kind,record_id,version,
        sensitivity,destination_type,destination_name,created_at,summary)
        SELECT gen_random_uuid(),'fixture:plant','agent/'||a.id,'response',r.record_id,r.version,
        'shareable','agent','fixture-plant',now()- CASE WHEN i<=503 THEN interval '1 minute'
        WHEN i=504 THEN interval '12 hours' ELSE interval '2 days' END,
        'Reported done CAIRN-914' FROM generate_series(1,505) i
        CROSS JOIN (SELECT id FROM fixture_station ORDER BY key LIMIT 1) a
        CROSS JOIN (SELECT record_id,version FROM cairn.record_version WHERE repo='fixture:plant' LIMIT 1) r;
        INSERT INTO cairn.campaign_coordinator_handoff(handoff_id,request_id,repo,campaign,role_name,role_address,
        from_principal,to_principal,to_agent_id,to_execution_id,handoff_record_id,handoff_version,reason,database_generation)
        SELECT gen_random_uuid(),gen_random_uuid(),'fixture:plant','search-rework','root','role/search-rework/root',
        'fixture','agent/'||id,id,execution,gen_random_uuid(),1,'PRIVATE-HANDOFF',0 FROM fixture_station LIMIT 1;
        INSERT INTO cairn.capture_observation(observation_id,caller,repo,harness,hook_event,method,session_sha256,
        outcome,native_session_id,observed_at)
        SELECT gen_random_uuid(),'fixture','fixture:plant','codex',kind,'test',repeat('1',64),'empty',key,now()
        FROM (VALUES ('PreCompact'),('PreCompact'),('SessionEnd')) k(kind)
        CROSS JOIN (SELECT key FROM fixture_station WHERE harness='codex' LIMIT 1) a;""")
    # The SessionEnd hook can arrive just after the watcher retired the session.
    stopped = seed.sql("""UPDATE cairn.agent_session SET expires_at=now()-interval '1 second',
        metadata=metadata||'{"harness":"codex"}' WHERE native_session_id='past-member-stop'
        RETURNING 'agent-'||ordinal""")
    seed.sql("""INSERT INTO cairn.capture_observation(observation_id,caller,repo,harness,hook_event,method,session_sha256,
        outcome,native_session_id,observed_at) VALUES(gen_random_uuid(),'fixture','fixture:plant','codex','SessionEnd',
        'test',repeat('2',64),'empty','past-member-stop',now())""")
    page = context.new_page()
    try:
        page.goto(url + "/shift?type=stopped")
        page.locator(f'#shift-rows a[href="/agent/{stopped}"]').wait_for()
        page.goto(url + "/shift")
        page.locator("#shift-rows li").first.wait_for()
        get = lambda hours, kind="": page.request.get(url + f"/api/swarm/shift?hours={hours}&type={kind}").json()["shift"]
        assert page.request.get(url+"/api/swarm/shift?hours=1").status == 400
        assert page.request.get(url+"/api/swarm/shift?type=merged").status == 400
        # CAIRN-915: the seeded ledger wrote the first journal records, so
        # completed and decided count from that cutover and say so. CAIRN-918:
        # before the landing tool's first notice, landed has no source.
        assert "landed" not in get(8)["since"] and set(get(8)["since"]) == {"completed", "decided"}
        page.locator("#shift-total-landed:text-is('Not available · no landing notice yet')").wait_for()
        assert re.fullmatch(r"\d[\d,]* since .+", page.locator("#shift-total-completed").inner_text())
        before = page.locator("#shift-before").inner_text()
        assert "Completed and decided: not available before" in before and "Landed: not available." in before
        # Two notices of the landing tool (one names a session), one older,
        # and one row from another principal, which is not counted.
        seed.sql("""INSERT INTO cairn.landing_notice(repo,project,commit_sha,subject,harness,native_session_id,publisher,request_id,landed_at)
            SELECT 'fixture:plant','cairn',md5(i::text)||left(md5(i::text),8),'Land slice '||i||' CAIRN-918',
              CASE WHEN i=1 THEN 'codex' END,CASE WHEN i=1 THEN a.key END,
              CASE WHEN i=4 THEN 'agent/other' ELSE 'agent/git-land' END,gen_random_uuid(),
              now()-CASE WHEN i=3 THEN interval '2 days' WHEN i=1 THEN interval '0' ELSE interval '1 minute' END
            FROM generate_series(1,4) i CROSS JOIN (SELECT key FROM fixture_station WHERE harness='codex' LIMIT 1) a;""")
        deadline = time.monotonic() + 30
        while get(8)["totals"].get("landed") != 2:
            assert time.monotonic() < deadline, get(8)["totals"]
            time.sleep(0.5)
        # A fresh load shows them (a 500-row Shift snapshot is not re-sent at once).
        page.goto(url + "/shift")
        page.locator("#shift-total-landed:text-matches('^2')").wait_for()
        landed = get(8, "landed")["rows"]
        assert len(landed) == 2 and all(re.fullmatch(r"cairn@[0-9a-f]{8} · Land slice [12] CAIRN-918", r["summary"]) for r in landed), landed
        assert any(r.get("agent") for r in landed) and all(r["issues"][0]["name"] == "CAIRN-918" for r in landed)
        previous = 0
        for hours in (8,24,168):
            data = get(hours)
            counts = data["totals"]
            period = f"now()-interval '{hours} hours' AND now()"
            expected = seed.sql(f"""SELECT
                (SELECT count(*) FROM cairn.agent_event WHERE repo='fixture:plant' AND kind='response' AND created_at BETWEEN {period}),
                (SELECT count(*) FROM cairn.agent_session WHERE repo='fixture:plant' AND started_at BETWEEN {period}),
                (SELECT count(*) FROM cairn.campaign_coordinator_handoff WHERE repo='fixture:plant' AND created_at BETWEEN {period}),
                (SELECT count(*) FROM cairn.agent_event e JOIN cairn.record_version v USING(record_id,version)
                WHERE e.publisher='fixture-plant' AND e.repo='fixture:plant' AND e.kind IN ('request','notice')
                AND v.task_id LIKE 'coordination/swarm/%' AND e.created_at BETWEEN {period}),
                (SELECT count(*) FROM cairn.campaign_ledger_transition WHERE repo='fixture:plant' AND kind='assignment'
                AND new_status='completed' AND changed_at BETWEEN {period}),
                (SELECT count(*) FROM cairn.campaign_ledger_transition WHERE repo='fixture:plant' AND kind='decision'
                AND new_status='settled' AND changed_at BETWEEN {period}),
                (SELECT count(*) FROM cairn.landing_notice WHERE repo='fixture:plant' AND publisher='agent/git-land'
                AND landed_at BETWEEN {period})""")
            kinds = ("reply","started","handoff","write","completed","decided","landed")
            assert [counts.get(k, 0) for k in kinds] == list(map(int,expected.split("|"))), (counts, expected)
            # The Line ticket fixture adds one completion to the original 496.
            # Removing the ticket leaves its Shift journal entry intact.
            assert counts["completed"] == 497 and counts["decided"] == 1 and counts["landed"] == (3 if hours == 168 else 2), counts
            assert counts["stopped"] == 2 and counts["compaction"] == 1
            assert counts["reply"] > previous
            previous = counts["reply"]
            keys = [e["key"] for e in data["rows"]]
            assert len(set(keys)) == len(keys) == 500 < sum(counts.values())
            assert keys == [e["key"] for e in get(hours)["rows"]]
            assert set(counts) == {"reply","write","started","handoff","compaction","stopped","completed","decided","landed"}
            # A ledger item's one-line summary may be on Shift (section 6).
            assert "PRIVATE-" not in json.dumps(data).replace("PRIVATE-LEDGER", "")
            assert len(get(hours,"handoff")["rows"]) == 1
        page.locator("html[data-store-ready=true]").wait_for()
        assert re.search(r"\d{1,2}:\d{2}",page.locator("#shift-rows time").first.inner_text())
        for width,height in [(1280,800),(390,844)]:
            page.set_viewport_size({"width":width,"height":height})
            assert page.locator("#shift-hours").is_visible() and page.locator("#shift-type").is_visible()
            assert page.locator("#shift-rows li").first.bounding_box()["y"] < height-50
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            page.screenshot(path=str(seed.directory / f"shift-{width}.png"))
        page.locator("#shift-hours").select_option("24")
        page.locator("#shift-type").select_option("reply")
        page.get_by_role("button",name="Apply").click()
        page.locator("#shift-period:text-matches('24 hours')").wait_for()
        page.locator("#shift-rows li").first.wait_for()
        assert "500 of " in page.locator("#shift-shown").inner_text()
        assert page.locator("#shift-rows strong").all_text_contents() == ["Reply"]*500
        assert page.locator('#shift-rows a[href="https://tracker.example.invalid/issues/CAIRN-914"]').count() > 0
        page.goto(url)
        page.locator("#plant-shift-gaps:text-matches('2 landed')").wait_for()
        dated = page.locator("#plant-shift-gaps").inner_text()
        assert re.fullmatch(r"497 completed · 1 decided since [^·]+ · 2 landed", dated), dated
        assert "PRIVATE-" not in page.request.get(url + "/api/swarm/plant").text()
        page.set_viewport_size({"width":1280,"height":800})
        assert page.locator("#shift-recent li").count() == 3 and page.locator("#shift-preview").is_visible()
        page.set_viewport_size({"width":390,"height":844})
        assert page.locator("#shift-preview").is_hidden()
        page.locator("#plant-shift").scroll_into_view_if_needed()
        assert page.locator("#plant-shift").bounding_box()["y"] < 800
    finally:
        page.close()


def inspect_capacity(seed, plant, url):
    page = plant.context.new_page()
    flag = seed.directory / "windows-failed"
    mode = seed.directory / "mode"
    observations = seed.directory / "windows.json"
    originals = observations.read_text()
    try:
        page.goto(url + "/capacity")
        page.locator("#capacity-risks li").first.wait_for()
        data = page.request.get(url + "/api/swarm/capacity").json()["capacity"]
        assert data["total"] == sum(data["bands"]) + data["historic"] + data["unknown"] == 100
        assert data["bands"] == [1, 1, 2, 6] and data["historic"] == 1 and data["unknown"] == 89
        assert set(data["highest"]) == {"agent", "used", "at"}
        assert set(data["risks"][0]) == {"agent", "used", "at", "line", "line_id", "state", "compactions"}
        assert "PRIVATE-" not in json.dumps(data)
        for width, height in [(1280,800), (390,844)]:
            page.set_viewport_size({"width":width,"height":height})
            plant.set_viewport_size({"width":width,"height":height})
            plant.locator("#plant-capacity").scroll_into_view_if_needed()
            for frame, selector in [(plant,"#plant-capacity"), (page,"#capacity-screen .quota")]:
                box = frame.locator(selector).bounding_box()
                assert box and box["y"] >= 0 and box["y"] + box["height"] < height - (45 if width == 390 else 0), (width,selector,box)
            # AC-102: each frame names what it measures, and no percent stands alone.
            # A low window is said in words, not by its colour alone.
            assert "Quota of Codex B, weekly window: 88% used, low" in plant.locator("#plant-capacity").inner_text()
            for frame, selector in [(plant,"#plant-capacity"), (page,"#capacity-quota")]:
                text = frame.locator(selector).inner_text()
                assert re.findall(r"\d+%", text) and not re.search(r"\d+%(?! (used|left))", text), text
            assert "Context of " + data["highest"]["agent"] in plant.locator("#capacity-peak").inner_text()
            rows = page.locator("#capacity-risks li")
            assert rows.count() == 5 and page.locator("#capacity-more summary").is_visible()
            for i, expected in enumerate(data["risks"][:5]):
                row = rows.nth(i)
                assert row.locator("a").first.inner_text() == expected["agent"]
                assert "% used" in row.inner_text() and "ago" in row.inner_text()
                assert "90% used" in row.get_by_role("img").get_attribute("aria-label")
                assert row.bounding_box()["y"] + row.bounding_box()["height"] < height - (45 if width == 390 else 0)
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            page.screenshot(path=str(seed.directory / f"capacity-{width}.png"))
        page.locator("#capacity-more summary").click()
        assert page.locator("#capacity-more li").first.is_visible()
        page.locator("#fresh").click()
        page.locator("#window-age:text-matches('live')").wait_for()
        page.keyboard.press("Escape")
        flag.touch()
        page.locator("#capacity-note:text-matches('reader failed since')").wait_for(timeout=35000)
        assert page.locator(".context-meter").count() == 0
        assert page.locator("#capacity-risks a").first.inner_text() == data["highest"]["agent"]
        failed = page.request.get(url + "/api/swarm/capacity").json()
        assert failed["capacity"]["unknown"] == 100 and not any(failed["capacity"]["bands"])
        assert failed["tick"]["windows"]["failed"] and failed["tick"]["windows"]["good"]
        for failure, minrows, sources in [("", 2, "windows"), ("panes", 1, "panes, windows")]:
            mode.write_text(failure)
            plant.wait_for_function("s=>document.querySelector('#status').textContent === s", arg="Not readable: " + sources, timeout=30000)
            assert plant.locator("#status").evaluate("e=>e.clientHeight < 2*parseFloat(getComputedStyle(e).lineHeight)")
            visible = plant.locator("#lines li").evaluate_all("""
                rows=>rows.filter(e=>e.getBoundingClientRect().top>=document.querySelector('header').getBoundingClientRect().bottom &&
                      e.getBoundingClientRect().bottom<=document.querySelector('.bottom').getBoundingClientRect().top).length""")
            assert visible >= minrows, (sources, visible)
            if not failure:
                # CAIRN-942: the longest name the service can send (an account
                # of 64 characters that the map does not name) with a window
                # that the service does not name keeps the quota measure on
                # one line and two line rows above the navigation at 390 px.
                long_name = "a" * 64
                usage = json.loads(json.dumps(seed.usage))
                unnamed = dict(usage["accounts"][4]["windows"][0], duration_seconds=None, remaining_percent=3, resets_at="@+3600")
                usage["accounts"].append(dict(usage["accounts"][0], account_id=long_name, observed_at="@-60", windows=[unnamed]))
                quota_file = seed.directory / "quota.json"
                quota_file.write_text(json.dumps(usage))
                try:
                    plant.locator("#plant-quota .quota-name").filter(has_text=long_name).wait_for(timeout=20000)
                    plant.wait_for_function("() => document.querySelector('#plant-quota .quota-name').style.maxWidth !== ''")
                    fit = plant.evaluate("""() => {
                        const q = document.querySelector('#plant-quota'), n = q.querySelector('.quota-name');
                        const top = document.querySelector('header').getBoundingClientRect().bottom;
                        const nav = document.querySelector('.bottom').getBoundingClientRect().top;
                        const rows = [...document.querySelectorAll('#lines li')].filter(e =>
                            e.getBoundingClientRect().top >= top && e.getBoundingClientRect().bottom <= nav).length;
                        // The words after the name, with the figure and "low", are not cut.
                        const text = document.createRange();
                        text.setStartAfter(n);
                        text.setEnd(q, q.childNodes.length);
                        return {rows, lines: Math.round(q.clientHeight / parseFloat(getComputedStyle(q).lineHeight)),
                            clipped: text.getBoundingClientRect().right > q.getBoundingClientRect().right + 0.5,
                            shortened: n.scrollWidth > n.clientWidth, text: q.innerText, title: n.title,
                            figure: document.querySelector('#plant-capacity').getBoundingClientRect().height};
                    }""")
                    assert fit["text"] == f"Quota of {long_name}, a window with no name: 97% used, low", fit
                    assert fit["rows"] >= 2 and fit["lines"] == 1 and not fit["clipped"], fit
                    assert fit["shortened"] and fit["title"] == long_name, fit
                    plant.screenshot(path=str(seed.directory / "plant-long-quota-390.png"))
                    print("Plant 390x844 long quota name figure", round(fit["figure"]), "rows", fit["rows"], flush=True)
                finally:
                    quota_file.write_text(json.dumps(seed.usage))
                plant.locator("#plant-quota").filter(has_text="Quota of Codex B").wait_for(timeout=20000)
        mode.write_text("store")
        plant.locator("#status:text-matches('store')").wait_for(timeout=20000)
        changed = json.loads(originals)
        peak = next(w for w in changed.values() if w["used_tokens"] > 100)
        peak["used_tokens"] = 93
        observations.write_text(json.dumps(changed))
        flag.unlink()
        page.locator("#capacity-risks li").first.get_by_text("96% used", exact=False).first.wait_for(timeout=35000)
        assert page.locator("#status").inner_text().startswith("Not readable: store")
        mode.write_text("")
        page.locator("html[data-store-ready=true]").wait_for(timeout=20000)
        assert "96% used" in page.locator("#capacity-risks li").first.inner_text()
    finally:
        page.close()
        flag.unlink(missing_ok=True)
        mode.write_text("")
        observations.write_text(originals)


# Slice 8: quota and tokens come from two host services, each with its own
# reader. The fixture serves invented answers through the real readers.
def inspect_quota(seed, plant, url):
    page = plant.context.new_page()
    quota_failed = seed.directory / "quota-failed"
    tokens_failed = seed.directory / "tokens-failed"
    mode = seed.directory / "mode"
    meters = "#quota-rows .quota-meter"

    def row(name):
        return page.locator("#quota-rows li.quota-row").filter(has=page.locator("strong", has_text=re.compile("^" + re.escape(name) + "$")))

    def capacity():
        return page.request.get(url + "/api/swarm/capacity").json()

    try:
        page.goto(url + "/capacity")
        page.locator(meters).first.wait_for(timeout=20000)
        answer = capacity()
        data, tick = answer["capacity"], answer["tick"]
        quota, tokens = data["quota"], data["tokens"]
        assert tick["quota"]["status"] == tick["tokens"]["status"] == "live", tick
        # The time of a read goes with the tick: a read alone sends no snapshot.
        assert quota["source"] == {"status": "live"} == tokens["source"] and tick["quota"]["read"] and tick["tokens"]["read"]
        assert re.fullmatch(r"Read \d\d:\d\d( [AP]M)?\.", page.locator("#quota-reader").inner_text())
        # Nothing of a service but checked names and numbers leaves the server,
        # and no binding or account name of a mapped subscription does.
        sent = json.dumps(answer) + page.content() + plant.content()
        for private in ["PRIVATE-", "bind-", "claude-a", "codex-b", "window_id", "source_id"]:
            assert private not in sent, private
        # AC-54, AC-86: the agents by subscription and "subscription not known"
        # add up to the census. A subscription with no row of the service stays.
        rows = {r["name"]: r for r in quota["rows"]}
        assert list(rows) == ["Claude A", "Claude B", "Codex A", "Codex B", "Agy A", "agy-b", "codex-c"], list(rows)
        assert [len(rows[n]["agents"]) for n in ["Claude A", "Claude B", "Codex A", "Codex B", "Agy A"]] == [16, 16, 26, 14, 26]
        assert sum(len(r["agents"]) for r in quota["rows"]) + len(quota["unknown"]) == data["total"] == 100
        assert len(quota["unknown"]) == 2 and not quota.get("invalid")
        assert rows["Claude B"]["reading"] == "none" and "windows" not in rows["Claude B"]
        assert "The service reports no reading." in row("Claude B").inner_text() and "16 agents online" in row("Claude B").inner_text()
        assert rows["agy-b"]["unmapped"] and rows["agy-b"]["agents"] == []
        assert "The agents of all rows together are 100, of 100 agents online." == page.locator("#quota-sum").inner_text()
        assert "2 agents online" in row("Subscription not known").inner_text()
        # AC-82: the one usage measure is the valid fresh window with the least
        # left: not the invalid, not the reset and not the old one.
        assert quota["least"] == {"name": "Codex B", "window": "weekly window", "used": 88, "left": 12, "low": True, "at": quota["least"]["at"]}
        states = [w["state"] for w in rows["agy-b"]["windows"]]
        assert states == ["invalid", "invalid", "historic"], states
        assert all("left" not in w and "used" not in w for w in rows["agy-b"]["windows"][:2])
        assert rows["codex-c"]["reading"] == "old" and rows["codex-c"]["windows"][0]["state"] == "old"
        for width, height in [(1280, 800), (390, 844)]:
            page.set_viewport_size({"width": width, "height": height})
            measure = page.locator("#capacity-quota")
            text = measure.inner_text()
            assert re.fullmatch(r"Quota of Codex B, weekly window: 88% used of the allowance of this window, read \d+ (s|min) ago · low: under 15% left", text), text
            box = measure.bounding_box()
            risk = page.locator("#capacity-risks li").first.bounding_box()
            assert risk["y"] < box["y"] and box["y"] + box["height"] < height - (45 if width == 390 else 0), (width, box)
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            page.screenshot(path=str(seed.directory / f"quota-{width}.png"), full_page=True)
        # AC-54, AC-20: a row says used and left in words, the window, the reset
        # and the age. 12% left is low; 16% left is not.
        weekly = row("Claude A").locator(".quota-window").nth(0)
        assert re.search(r"38% used, 62% left of the weekly window, resets in 3 d \d+ h, read \d+ (s|min) ago", weekly.inner_text()), weekly.inner_text()
        assert "limit: 15% left" in weekly.inner_text() and "% of the window has passed" in weekly.inner_text()
        assert "covers demo:weekly (provider pool)" in weekly.inner_text()
        label = weekly.get_by_role("img").get_attribute("aria-label")
        assert label.startswith("38% used; limit: 15% left; ") and label.endswith("% of the window has passed"), label
        assert weekly.locator(".quota-meter u").count() == 1 and weekly.locator(".low").count() == 0
        five = row("Claude A").locator(".quota-window").nth(1)
        assert "84% used, 16% left of the 5-hour window" in five.inner_text() and five.locator(".low").count() == 0
        low = row("Codex B").locator(".quota-window")
        assert "88% used, 12% left of the weekly window" in low.inner_text() and low.locator("b.low").count() == 1 and low.locator(".quota-meter.low").count() == 1
        amber = low.locator("b.low").evaluate("e => getComputedStyle(e).color")
        assert amber != five.locator("b").evaluate("e => getComputedStyle(e).color")
        assert "52% used, 48% left" in row("Codex A").inner_text()  # 48.4% left is never rounded up
        # A window that the service does not name keeps its number, and has no
        # mark for time passed.
        unnamed = row("Agy A").locator(".quota-window")
        assert "39% left of a window that the service does not name, 61% used, resets in 1 d" in unnamed.nth(0).inner_text()
        assert "the service gives no time of reset" in unnamed.nth(1).inner_text()
        assert unnamed.locator(".quota-meter").count() == 2 and unnamed.locator(".quota-meter u").count() == 0
        assert "has passed" not in row("Agy A").inner_text()
        assert "the service does not say what this window covers" in unnamed.nth(0).inner_text()
        # AC-86, AC-64, AC-19: a value that cannot be true, a reading from
        # before the reset of its window and a reading that is too old show no
        # bar; the old one keeps its age.
        bad = row("agy-b")
        assert bad.inner_text().count("not known: the reading is not valid") == 2 and bad.locator(".quota-meter").count() == 0
        assert "104" not in bad.inner_text() and "-3" not in bad.inner_text()
        assert re.search(r"5-hour window: historic, its window has reset since this reading: 96% used, 4% left, read \d+ (s|min) ago", bad.inner_text()), bad.inner_text()
        old = row("codex-c")
        assert old.locator(".quota-meter").count() == 0 and old.locator(".low").count() == 0
        assert re.search(r"last reading: 0% used, 100% left of the 30-day window, read 8 d ago", old.inner_text()), old.inner_text()
        assert page.locator(meters).count() == 6
        # Every percent of the part has its word.
        part = page.locator("#quota-rows").inner_text()
        assert not re.search(r"\d+%(?! (used|left|of the window has passed))", part), part
        # AC-55: the token total has its unit, scope, period in UTC, fidelity
        # and age. No screen names a cost or a price.
        assert tokens["total"] == 459000000 and tokens["fidelity"] == ["exact", "scraped"]
        assert set(tokens) == {"source", "total", "from", "until", "fidelity", "coverage", "page"}
        assert re.fullmatch(r"459\.0 million tokens, all harnesses that the token service of this host counts, counted \d+ (s|min) ago", page.locator("#token-total").inner_text())
        assert re.fullmatch(r"Period: \d+ \w+, 00:00 to \d\d:\d\d UTC\. This is the count of one UTC day as the token service keeps it, not a rolling 24 hours\.", page.locator("#token-period").inner_text())
        assert page.locator("#token-fidelity").inner_text() == "How exact, as the token service reports it: exact, scraped."
        assert page.locator("#quota-page").get_attribute("href") == "https://usage.example.invalid/quota"
        assert page.locator("#token-page").get_attribute("href") == "https://usage.example.invalid/tokens"
        assert page.locator("#token-page").get_attribute("rel") == "noreferrer"
        for frame in [page, plant]:
            words = frame.locator("body").inner_text()
            assert not re.search(r"\bcosts?\b|[$€£]\s?\d|\d\s?(USD|EUR|dollars)", words, re.I)
        # The list of the freshness control names both readers.
        page.locator("#fresh").click()
        assert page.locator("#quota-age").inner_text().startswith("live · last read ")
        assert page.locator("#token-age").inner_text().startswith("live · last read ")
        page.keyboard.press("Escape")
        # An update keeps an opened list of agents and the focus in it.
        fold = row("Codex B").locator("summary")
        fold.focus()
        page.keyboard.press("Enter")
        first = row("Codex B").locator("details a").first
        assert first.inner_text() == rows["Codex B"]["agents"][0] and not unlinked_agents(page)
        first.focus()
        usage = json.loads(json.dumps(seed.usage))
        usage["accounts"][0]["windows"][0]["remaining_percent"] = 61
        (seed.directory / "quota.json").write_text(json.dumps(usage))
        row("Claude A").get_by_text("39% used, 61% left", exact=False).wait_for(timeout=15000)
        assert row("Codex B").locator("details").evaluate("e => e.open")
        assert page.evaluate("document.activeElement.textContent") == rows["Codex B"]["agents"][0]
        (seed.directory / "quota.json").write_text(json.dumps(seed.usage))
        # N7 on Station: the subscription by name, or "not known".
        station = plant.context.new_page()
        try:
            for label, words in [(rows["Claude A"]["agents"][0], "Subscription: Claude A"), (quota["unknown"][0], "Subscription: not known")]:
                station.goto(url + "/agent/" + label)
                station.locator("#station-agent").get_by_text(words, exact=True).wait_for(timeout=20000)
                assert not re.search(r"\bcosts?\b|[$€£]\s?\d", station.locator("body").inner_text(), re.I)
        finally:
            station.close()

        # AC-87: the quota reader fails alone. Its values are last good ones,
        # in words, with no bar and no mark for low. The rows and their agents
        # stay, and the tokens stay as they are read.
        before = page.locator("#token-total").inner_text().split(", counted")[0]
        quota_failed.touch()
        page.locator("#capacity-quota:text-matches('not readable since')").wait_for(timeout=20000)
        text = page.locator("#capacity-quota").inner_text()
        assert re.fullmatch(r"Quota of Codex B, weekly window: last good reading 88% used of the allowance of this window, read \d+ (s|min) ago · not readable since \d\d:\d\d( [AP]M)? \(refused\)", text), text
        assert page.locator(meters).count() == 0 and page.locator("#capacity-screen .low").count() == 0
        assert "last reading: 88% used, 12% left of the weekly window" in row("Codex B").inner_text()
        assert "14 agents online" in row("Codex B").inner_text() and "16 agents online" in row("Claude B").inner_text()
        assert "No row is marked as low." in page.locator("#quota-reader").inner_text()
        failed = capacity()
        assert failed["tick"]["quota"]["status"] == "not readable" and failed["tick"]["quota"]["reason"] == "refused"
        assert failed["tick"]["quota"]["failed"] and failed["tick"]["quota"]["read"]
        assert failed["tick"]["tokens"]["status"] == "live" and failed["tick"]["store"] == "live"
        assert not failed["capacity"]["quota"]["least"].get("low")
        assert all(w["state"] != "fresh" and not w.get("low") and "passed" not in w
                   for r in failed["capacity"]["quota"]["rows"] for w in r.get("windows", []))
        assert "PRIVATE-" not in json.dumps(failed) and "PRIVATE-" not in page.content()
        assert page.locator("#token-total").inner_text().startswith(before + ", counted ")
        assert page.locator("#status").inner_text() == "Not readable: quota"
        # AC-64: the failed reader is named on Plant, and its figure says since when.
        plant.locator("#plant-quota").filter(has_text=re.compile(r"^Quota: not readable since \d\d:\d\d( [AP]M)?$")).wait_for(timeout=20000)
        assert plant.locator("#plant-quota .low").count() == 0 and "%" not in plant.locator("#plant-quota").inner_text()
        assert plant.locator("#status").inner_text() == "Not readable: quota"
        assert plant.locator("html[data-store-ready=true]").count() == 1
        for path in ["/line/campaign%3Asearch-rework", "/agent/" + rows["Claude A"]["agents"][0]]:
            other = plant.context.new_page()
            try:
                other.goto(url + path)
                other.locator("#status:text-is('Not readable: quota')").wait_for(timeout=20000)
                # What needs only the store still works.
                other.locator("html[data-store-ready=true]").wait_for(timeout=20000)
            finally:
                other.close()
        page.locator("#fresh").click()
        assert re.match(r"not readable since \S+( [AP]M)? \(refused\) · last good ", page.locator("#quota-age").inner_text())
        assert page.locator("#token-age").inner_text().startswith("live")
        page.keyboard.press("Escape")
        # The store fails and returns. That does not clear the failed reader.
        mode.write_text("store")
        page.locator("#status:text-matches('store')").wait_for(timeout=20000)
        assert "quota" in page.locator("#status").inner_text()
        mode.write_text("")
        page.locator("html[data-store-ready=true]").wait_for(timeout=20000)
        assert page.locator("#status").inner_text() == "Not readable: quota" and page.locator(meters).count() == 0
        # The tokens fail while quota is failed, and quota returns alone.
        tokens_failed.touch()
        page.locator("#token-total:text-matches('not readable since')").wait_for(timeout=20000)
        assert re.fullmatch(re.escape(before) + r", last good reading \d\d:\d\d( [AP]M)? · not readable since \d\d:\d\d( [AP]M)? \(refused\)", page.locator("#token-total").inner_text()), page.locator("#token-total").inner_text()
        assert page.locator("#status").inner_text() == "Not readable: quota, tokens"
        quota_failed.unlink()
        page.locator(meters).first.wait_for(timeout=20000)
        assert page.locator(meters).count() == 6 and row("Codex B").locator("b.low").count() == 1
        assert "not readable since" in page.locator("#token-total").inner_text()
        assert page.locator("#status").inner_text() == "Not readable: tokens"
        back = capacity()
        assert back["tick"]["quota"] == {"status": "live", "read": back["tick"]["quota"]["read"]}
        assert back["capacity"]["tokens"]["total"] == 459000000 and back["capacity"]["tokens"]["source"]["status"] == "not readable"
        # The tokens return alone, with their own new reading.
        changed = dict(seed.tokens, days=[dict(seed.tokens["days"][1], total_tokens=460500000)])
        (seed.directory / "tokens.json").write_text(json.dumps(changed))
        tokens_failed.unlink()
        page.locator("#token-total").filter(has_text=re.compile(r"^460\.5 million tokens.*counted")).wait_for(timeout=20000)
        page.wait_for_function("() => document.querySelector('#status').textContent === ''", timeout=20000)
        # A count that the service has not renewed is old by its own time:
        # live at 20 minutes, old past the 21-minute limit (CAIRN-943).
        # Each step changes the total by 1 million, so that the new read is
        # seen: the read time is kept to the minute.
        def tokens_at(generated_at, total):
            day = dict(changed["days"][0], total_tokens=total)
            (seed.directory / "tokens.json").write_text(json.dumps(dict(changed, days=[day], generated_at=generated_at)))
        tokens_at("@-1200", 461500000)
        page.locator("#token-total").filter(has_text=re.compile(r"^461\.5 million tokens.*counted")).wait_for(timeout=20000)
        tick = capacity()["tick"]["tokens"]
        assert tick["status"] == "live" and "reason" not in tick, tick
        assert capacity()["capacity"]["tokens"]["total"] == 461500000
        assert "old" not in page.locator("#token-total").inner_text() and page.locator("#status").inner_text() == ""
        tokens_at("@-1320", 462500000)
        deadline = time.monotonic() + 20
        while (tick := capacity()["tick"]["tokens"]).get("reason") != "reading too old":
            assert time.monotonic() < deadline, ("count not old at 22 minutes", tick)
            time.sleep(0.25)
        page.locator("#token-total:text-matches('old, no new reading since')").wait_for(timeout=20000)
    finally:
        page.close()
        quota_failed.unlink(missing_ok=True)
        tokens_failed.unlink(missing_ok=True)
        mode.write_text("")
        seed.write_host_services()


def inspect_directory(seed, plant, url):
    page = plant.context.new_page()
    try:
        page.goto(url + "/agents")
        page.locator("#directory-list li.directory-row").first.wait_for()
        page.locator("html[data-store-ready=true]").wait_for()
        data = page.request.get(url + "/api/swarm/agents").json()
        assert set(data) == {"agents", "tick"}
        d = data["agents"]
        assert set(d) == {"agents", "total", "panes"} and d["panes"] == "live"
        assert d["total"] == len(d["agents"]) == 100
        allowed = {"label", "project", "line", "model", "harness", "host", "pane", "state"}
        assert all(set(a) <= allowed for a in d["agents"])
        assert "PRIVATE-" not in json.dumps(data)
        paned = [a for a in d["agents"] if a["pane"]]
        assert sorted(a["pane"] for a in paned) == ["w7:p3", "w7:p4", "w7:p4"]
        assert page.locator(".directory-row").filter(has_text="w7:p4 (shared by 2 agents)").count() == 2
        single = next(a for a in paned if a["pane"] == "w7:p3")
        assert page.get_by_role("heading", name="Agent directory", exact=True).is_visible()
        assert "100 agents online" in page.locator("#directory-count").inner_text()
        for width, height in [(1280, 800), (390, 844), (320, 568)]:
            page.set_viewport_size({"width": width, "height": height})
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), width
            assert page.locator(".directory-row").count() == 100
            first = page.locator(".directory-row").first
            assert first.locator("a[href^='/agent/agent-']").count() == 3
            assert first.bounding_box()["y"] < height
            if width != 320:
                page.screenshot(path=str(seed.directory / f"directory-{width}.png"))
        # A value that no source reported is named as missing.
        missing = page.locator(".directory-row").filter(has_text="No matching pane").first
        assert "No matching pane" in missing.inner_text() and "Not reported" in missing.inner_text()
        # Keyboard only: search, reach the one match, open its Station.
        page.set_viewport_size({"width": 1280, "height": 800})
        search = page.get_by_label("Find an agent")
        search.focus()
        page.keyboard.type("w7:p3")
        assert page.locator(".directory-row").count() == 1
        assert "1 of 100 online agents match" in page.locator("#directory-count").inner_text()
        assert page.url.endswith("/agents?q=w7%3Ap3")
        page.keyboard.press("Tab")
        assert page.evaluate("document.activeElement.dataset.agent") == single["label"]
        # An update draws the rows again and keeps the focus and the filter.
        page.wait_for_timeout(2500)
        assert page.evaluate("document.activeElement.dataset.agent") == single["label"]
        assert page.locator(".directory-row").count() == 1
        # A store that is not readable keeps the rows and dates them.
        mode = seed.directory / "mode"
        mode.write_text("store")
        page.locator("#fresh:text-matches('Not live')").wait_for(timeout=20000)
        assert page.locator(".directory-row").count() == 1
        assert "last good" in page.locator("#directory-screen .last-good").inner_text()
        mode.write_text("")
        page.locator("html[data-store-ready=true]").wait_for(timeout=20000)
        assert page.locator("#directory-screen .last-good").inner_text() == ""
        # A session that is not online is found by its ID and opens its record.
        stopped = seed.sql("SELECT 'agent-'||ordinal FROM cairn.agent_session WHERE native_session_id='past-member-stop'")
        search.fill(stopped)
        assert page.locator(".directory-row").count() == 0
        lookup = page.locator(".directory-lookup a")
        assert lookup.get_attribute("href") == "/agent/" + stopped
        search.focus()
        page.keyboard.press("Tab")
        assert lookup.evaluate("e => e === document.activeElement")
        page.keyboard.press("Enter")
        page.locator("#station-line:text-matches('Stopped session')").wait_for()
        inbox = page.locator("#station-inbox")
        inbox.get_by_role("heading", name="Inbox", exact=True).wait_for()
        # The record says how fresh it is, like every other screen.
        page.locator("#fresh:text-matches('Live')").wait_for(timeout=15000)
        assert "ago" in page.locator("#station-line").inner_text()
        assert inbox.get_by_role("heading", name="Queue", exact=True).is_visible()
        assert inbox.locator("li").count() >= 1
        assert "Project: kestrel" in page.locator("#station-agent").inner_text()
        assert "Herdr pane: none, the session is not online" in page.locator("#station-agent").inner_text()
        assert inbox.get_by_role("button", name="Cancel this request").count() == 0
        message = "The selected delivery's message body."
        assert message not in page.content()
        inbox.get_by_role("button", name="Read this message").first.click()
        page.get_by_text(message, exact=True).wait_for()
        page.locator("#station-reader button").click()
        assert page.locator("#station-reader pre").text_content() == ""
        record = page.request.get(url + "/api/swarm/station?id=" + stopped).json()["station"]
        assert set(record) == {"invalid", "identity", "last_seen", "needs_key", "held", "queue", "ended", "remaining", "ended_total"}
        assert all(not t["id"] for t in record["queue"]) and "PRIVATE-" not in json.dumps(record)
        # The link names the inbox and moves focus to it.
        page.locator("#station-links").get_by_role("link", name="Inspect inbox").click()
        assert page.evaluate("document.activeElement.id") == "station-inbox"
        for width, height in [(1280, 800), (390, 844)]:
            page.set_viewport_size({"width": width, "height": height})
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), width
            page.screenshot(path=str(seed.directory / f"record-{width}.png"))
        assert unlinked_agents(page) == []
        page.goto(url + "/agent/agent-999999")
        page.locator("#station-line:text-matches('Unknown session')").wait_for()
        assert page.locator("#station-inbox").inner_text().strip() == ""
        assert page.locator("#station-links a[href='/agents']").count() == 1
    finally:
        page.close()


def check_readiness(context, url, census):
    # Drive startup, stale observations and malformed envelopes on the server clock.
    p = context.new_page()
    p.clock.install()
    p.add_init_script("""class FixtureSource extends EventTarget {
        constructor(){super();window.fixtureStream=this;}
        close(){}
        send(kind,value){this.dispatchEvent(new MessageEvent(kind,{data:JSON.stringify(value)}));}
    }
    window.EventSource=FixtureSource;""")
    try:
        p.goto(url)
        p.wait_for_function("() => !!window.fixtureStream")
        p.evaluate(
            """c=>{let s=window.fixtureStream;
            const now=Date.now();
            s.send('hello',{scope:'plant',started:new Date(now),stream:'fixture'});
            s.send('snapshot',c);
            s.send('tick',{store:'live',server_time:new Date(now),db_observed_at:new Date(now-1500)})}""",
            census,
        )
        assert p.locator("#fresh").inner_text() == "Waiting for the first read"
        assert p.locator("html").get_attribute("data-store-ready") == "false"
        assert not p.locator("#status").inner_text()
        assert not p.locator(".last-good:visible").count()
        assert p.locator("#plant-desk-coverage").inner_text().strip()
        p.evaluate("c => window.fixtureStream.send('snapshot', {...c, invalid:'fixture'})", census)
        assert f"last good count: {census['total']} agents" in p.locator("#total").inner_text()
        p.evaluate("c => window.fixtureStream.send('snapshot', c)", census)
        server_ms = int(time.time() * 1000)
        for skew in (-60000, 60000):
            p.clock.set_system_time((server_ms + skew) / 1000)
            device_skew = p.evaluate("Date.now()") - server_ms
            assert abs(device_skew - skew) < 5000, (device_skew, skew)
            for case, want in [
                ("fresh", True),
                ("missing-status", False),
                ("no-age", False),
                ("no-clock", False),
                ("old", False),
                ("prior-epoch", False),
                ("wrong-scope", False),
                ("lost", False),
                ("fresh", True),
            ]:
                result = p.evaluate(
                    """([name,now])=>{
                  const s=window.fixtureStream;
                  s.send('hello',{scope:name==='wrong-scope'?'other':'plant',
                      started:new Date(now-(name==='prior-epoch'?0:20000)),stream:'fixture'});
                  const tick={store:'live',server_time:new Date(now),
                      db_observed_at:new Date(now-(name==='old'?12000:name==='prior-epoch'?1000:0))};
                  if(name==='missing-status')delete tick.store;
                  if(name==='no-age')delete tick.db_observed_at;
                  if(name==='no-clock')delete tick.server_time;
                  if(name==='lost')tick.store='not readable';
                  s.send('tick',tick);
                  return document.documentElement.dataset.storeReady
                }""",
                    [case, server_ms],
                )
                assert result == str(want).lower(), (skew, case, result)
            p.clock.fast_forward(15000)
            assert p.locator("html").get_attribute("data-store-ready") == "false"
            assert "Not live" in p.locator("#fresh").inner_text()
        p.evaluate(
            """now=>window.fixtureStream.send('tick',{store:'live',server_time:new Date(now),
                db_observed_at:new Date(now),partial:true,omitted:42})""",
            server_ms,
        )
        assert "42 events not sent" in p.locator("#status").inner_text()
        assert p.locator("html").get_attribute("data-store-ready") == "false"
    finally:
        p.close()


def inspect_line(seed, context, url):
    seed.sql("""INSERT INTO cairn.campaign_ledger_item
        (repo,campaign,kind,item_key,owner,status,summary,detail,updated_by,source_record_id,source_version,event_id,delivery_id)
        SELECT c.repo,c.campaign,'assignment',v.key,'agent/'||owner.id,v.status,v.summary,v.detail,'fixture',
          CASE WHEN v.status='in_progress' THEN e.record_id END,
          CASE WHEN v.status='in_progress' THEN e.version END,
          e.event_id,f.delivery
        FROM cairn.agent_team_campaign c CROSS JOIN (VALUES
          ('ticket/test-plan','planned','Write a recovery test',
           '{"schema":"cairn.campaign-ticket/1","acceptance":"Test covers reconnection."}'),
          ('ticket/trace','dispatched','Trace the missed wake',
           '{"schema":"cairn.campaign-ticket/1","acceptance":"Locate the delivery."}'),
          ('ticket/inspect','review','Review the command output',
           '{"schema":"cairn.campaign-ticket/1","acceptance":"Check the captured output."}'),
          ('ticket/past-1','completed','Repair the script',
           '{"schema":"cairn.campaign-ticket/1","acceptance":"Run the script.","disposition":"done","resolution":"Passed."}'),
          ('ticket/past-2','cancelled','Transfer the test',
           '{"schema":"cairn.campaign-ticket/1","acceptance":"Add coverage.","disposition":"transferred","resolution":"Next campaign."}'),
          ('ticket/past-3','cancelled','Promote the investigation',
           '{"schema":"cairn.campaign-ticket/1","acceptance":"Find the cause.","disposition":"promoted","resolution":"Release backlog."}'),
          ('ticket/check-cursor','in_progress','Check cursor recovery',
           '{"schema":"cairn.campaign-ticket/1","acceptance":"A reconnect restores the latest cursor."}'),
          ('ticket/index-sweep','cancelled','Sweep older indexes',
           '{"schema":"cairn.campaign-ticket/1","acceptance":"List unused indexes.","disposition":"dropped","resolution":"The old indexes were retired."}')
        ) v(key,status,summary,detail)
        CROSS JOIN LATERAL (SELECT id FROM fixture_station WHERE campaigns ? c.campaign AND state='idle' ORDER BY key LIMIT 1) owner
        CROSS JOIN fixture_del f JOIN cairn.agent_event e ON f.event=e.event_id
        WHERE c.campaign='search-rework' AND f.i=CASE WHEN v.status='in_progress' THEN 10 ELSE 2001 END""")
    page = context.new_page()
    try:
        page.goto(url + "/?campaign=search-rework")
        page.locator("#line-name:text-is('search-rework')").wait_for()
        assert "/line/campaign" in page.url
        assert "496 completed" in page.locator("#line-header").inner_text()
        assert page.locator("#line-gates a[href^='/needs?row=']").count() > 0
        assert page.locator("#line-messages").get_attribute("tabindex") == "0"
        assert "PRIVATE-BOARD" not in page.locator("#line-screen").inner_text()
        tickets = page.locator("#line-tickets")
        for stage, count in [("planned", 1), ("dispatched", 1), ("in_progress", 1), ("review", 1), ("closed", 4)]:
            lane = tickets.locator(f'[data-stage="{stage}"]')
            assert lane.locator(".ticket-count").inner_text() == str(count)
        active = tickets.locator('[data-stage="in_progress"] summary', has_text="check-cursor")
        assert "Next · " in active.inner_text()
        active.click()
        card = tickets.locator("details.line-ticket[open]").first
        assert "Next · " in card.inner_text()
        assert "A reconnect restores the latest cursor." in card.inner_text()
        assert card.locator('dt:text-is("Result evidence") + dd').inner_text() == "Unavailable"
        assert card.locator("dd code").count() == 3
        closed = tickets.locator("summary", has_text="index-sweep")
        history = tickets.get_by_text("Earlier closed (1)", exact=True)
        assert not tickets.locator('[data-fold="ticket-history"] details summary').is_visible()
        history.click()
        assert tickets.locator('[data-fold="ticket-history"] details summary').is_visible()
        closed.click()
        assert "dropped" in closed.inner_text()
        assert tickets.get_by_text("The old indexes were retired.", exact=True).is_visible()
        assert tickets.locator('[data-fold="ticket/index-sweep"] dd code').count() == 0
        for width in (1280, 390):
            page.set_viewport_size({"width": width, "height": 900})
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            assert card.locator("dd").first.bounding_box()["width"] >= card.bounding_box()["width"] * 0.75
            first, second = [lane.bounding_box() for lane in tickets.locator(".ticket-lane").all()[:2]]
            assert (first["y"] == second["y"]) == (width == 1280)
            tickets.screenshot(path=str(seed.directory / f"line-tickets-{width}.png"))
        seed.sql("""UPDATE cairn.campaign_ledger_item SET status='review',revision=revision+1
            WHERE repo='fixture:plant' AND campaign='search-rework' AND item_key='ticket/check-cursor'""")
        page.reload()
        tickets.locator('[data-stage="review"] [data-fold="ticket/check-cursor"]').wait_for()
        assert tickets.locator('[data-stage="in_progress"] .ticket-count').inner_text() == "0"
        assert tickets.locator('[data-stage="review"] .ticket-count').inner_text() == "2"
        page.set_viewport_size({"width": 390, "height": 844})
        page.reload()
        page.locator("#line-agents > li").first.wait_for()
        page.evaluate("scrollTo(0,0)")
        work = page.locator("#line-working")
        if not work.inner_text():
            work = page.locator("#line-agents li").filter(has=page.locator('[data-state="working"]')).first
        assert "PRIVATE-TASK-MARKER" in work.inner_text()
        assert work.bounding_box()["y"] + work.bounding_box()["height"] < page.locator(".bottom").bounding_box()["y"]
        page.screenshot(path=str(seed.directory / "line-390.png"))
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        print("Line 390×844 working task bottom", round(work.bounding_box()["y"] + work.bounding_box()["height"]), flush=True)
        inspect_line_context(seed, page, url)
        inspect_line_stopped_figure(seed, context, url)
        # Only this synthetic member goes offline, with nothing open. The fold
        # remains inspectable during a store outage.
        member = seed.sql("""SELECT f.id FROM fixture_station f JOIN cairn.agent_session s ON s.agent_id=f.id
            WHERE f.campaigns ? 'search-rework' AND NOT s.stopped AND NOT EXISTS (SELECT 1 FROM cairn.agent_delivery d
            WHERE d.consumer='agent/'||f.id AND d.state IN ('pending','leased'))
            AND NOT EXISTS (SELECT 1 FROM cairn.agent_wait w JOIN cairn.agent_delivery d ON d.event_id=w.dependency_event_uuid
            WHERE d.consumer='agent/'||f.id AND w.state='waiting') ORDER BY f.key LIMIT 1""")
        seed.sql(f"UPDATE cairn.agent_session SET stopped=true WHERE agent_id='{member}'")
        fold = page.locator("#line-offline")
        fold.locator("summary:text-is('+1 offline')").click()
        assert " · last seen" in fold.inner_text() and fold.locator("a[href^='/agent/agent-']").count() == 1
        # CAIRN-893: a stopped member with a pending delivery stays outside
        # the fold with its open item and no action; the fold stays open.
        busy = seed.sql(f"""SELECT f.id FROM fixture_station f JOIN cairn.agent_session s ON s.agent_id=f.id
            WHERE f.campaigns ? 'search-rework' AND NOT s.stopped AND f.id<>'{member}' AND NOT EXISTS (SELECT 1 FROM cairn.agent_delivery d
            WHERE d.consumer='agent/'||f.id AND d.state IN ('pending','leased'))
            AND NOT EXISTS (SELECT 1 FROM cairn.agent_wait w JOIN cairn.agent_delivery d ON d.event_id=w.dependency_event_uuid
            WHERE d.consumer='agent/'||f.id AND w.state='waiting') ORDER BY f.key LIMIT 1""")
        busy_label = seed.sql(f"SELECT 'agent-'||ordinal FROM cairn.agent_session WHERE agent_id='{busy}'")
        queued = seed_request_to(seed, member, busy, "A fixture request to a member about to stop")
        seed.sql(f"UPDATE cairn.agent_session SET stopped=true WHERE agent_id='{busy}'")
        kept = page.locator("#line-offline-open > li").filter(has=page.locator(f'a[href="/agent/{busy_label}"]'))
        kept.wait_for(timeout=20000)
        text = kept.inner_text()
        assert "offline" in text and "queued · oldest" in text and "Actions not available: the agent is offline." in text, text
        assert kept.locator("button, form, input, textarea, select").count() == 0
        assert busy_label not in fold.locator("ul").inner_text()
        assert fold.evaluate("e => e.open") and fold.locator("summary").inner_text() == "+1 offline"
        for width in (390, 1280):
            page.set_viewport_size({"width": width, "height": 844})
            assert kept.is_visible() and page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            page.screenshot(path=str(seed.directory / f"line-offline-open-{width}.png"))
        # The fold stays as the owner left it through updates of the page.
        fold.locator("summary").click()
        seed.sql(f"UPDATE cairn.agent_delivery SET state='handled',completed_at=now() WHERE delivery_id='{queued}'")
        page.locator("#line-offline summary:text-is('+2 offline')").wait_for(timeout=20000)
        assert not fold.evaluate("e => e.open") and page.locator("#line-offline-open").is_hidden()
        fold.locator("summary").click()
        (seed.directory / "mode").write_text("store")
        page.locator("#fresh:text-matches('Not live')").wait_for()
        assert "last seen" in fold.inner_text()
        (seed.directory / "mode").write_text("")
        seed.sql(f"UPDATE cairn.agent_session SET stopped=false WHERE agent_id IN ('{member}','{busy}')")
        page.locator("html[data-store-ready=true]").wait_for()
        # Put twelve unaffiliated sessions in one disposable project.
        seed.sql("""UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{project}','"line-layout"')
            WHERE native_session_id IN (SELECT key FROM fixture_station WHERE project='orchard'
            AND jsonb_array_length(campaigns)=0 ORDER BY key LIMIT 12)""")
        page.set_viewport_size({"width":1280, "height":1100})
        page.goto(url + "/line/project%3Aline-layout")
        rows = page.locator("#line-agents > li")
        rows.nth(11).wait_for()
        assert rows.count() == 12 and rows.nth(11).bounding_box()["y"] + rows.nth(11).bounding_box()["height"] <= 1100
        assert page.locator("#line-header").inner_text().count("no campaign assignments, gates or roles") == 1
        page.screenshot(path=str(seed.directory / "line-1280.png"))
        print("Line 1280×1100 twelfth agent bottom", round(rows.nth(11).bounding_box()["y"] + rows.nth(11).bounding_box()["height"]), flush=True)
        for bookmark, target in (("/classic", "/"), ("/classic?campaign=search-rework", "/line/campaign:search-rework")):
            fresh = context.browser.new_context()
            try:
                redirected = fresh.new_page()
                redirected.goto(url + bookmark + "#token=" + TOKEN)
                redirected.locator("html[data-store-ready=true]").wait_for()
                assert redirected.evaluate("decodeURIComponent(location.pathname) + location.search + location.hash") == target
                assert redirected.locator('a[href^="/classic"]').count() == 0
            finally:
                fresh.close()
    finally:
        page.close()
        seed.sql("""DELETE FROM cairn.campaign_ledger_item WHERE campaign='search-rework'
            AND item_key IN ('ticket/check-cursor','ticket/index-sweep','ticket/test-plan','ticket/trace',
                             'ticket/inspect','ticket/past-1','ticket/past-2','ticket/past-3')""")
        (seed.directory / "mode").write_text("")
        seed.sql("""UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{project}','"orchard"')
            WHERE repo='fixture:plant' AND metadata->>'project'='line-layout'""")



def inspect_line_context(seed, page, url):
    """CAIRN-866: the campaign Line names the members whose context room
    cannot be judged, apart from the 90% rule, and marks their rows. A token
    count with no window size is one of them; a stopped member is not."""
    observations = seed.directory / "windows.json"
    originals = observations.read_text()
    members = dict(
        row.split("|")
        for row in seed.sql("""SELECT 'agent-'||s.ordinal, s.agent_id FROM cairn.agent_session s
            JOIN fixture_station f ON f.id=s.agent_id WHERE f.campaigns ? 'search-rework'
            AND NOT s.stopped ORDER BY s.ordinal""").splitlines()
    )
    line = "campaign:search-rework"
    agents = lambda: page.request.get(url + "/api/swarm/line?id=" + line).json()["line"]["agents"]
    online = [a["label"] for a in agents()]
    assert len(online) >= 3, online
    unsized, sized, stopped = online[0], online[1], online[2]
    try:
        page.set_viewport_size({"width": 1280, "height": 900})
        page.goto(url + "/line/campaign%3Asearch-rework")
        page.locator("#line-agents > li").first.wait_for()
        windows = json.loads(originals)
        for label in online:
            windows.pop(members[label], None)
        measured = (datetime.now(timezone.utc) - timedelta(minutes=2)).isoformat()
        windows[members[unsized]] = dict(used_tokens=412345, window_tokens=0, measured_at=measured, compactions=1)
        rule = "Fixture rule: this model runs a 100-token window"
        windows[members[sized]] = dict(used_tokens=40, window_tokens=100, measured_at=measured, compactions=1,
                                       window_source="assumed", window_rule=rule, source="claude transcript")
        windows[members[unsized]]["source"] = "PRIVATE-SOURCE-NAME"
        observations.write_text(json.dumps(windows))
        note = page.locator("#line-unjudged")
        note.filter(has_text=unsized + " (window size not known)").wait_for(timeout=35000)
        cannot = [l for l in online if l != sized]
        text = note.inner_text()
        assert text.startswith(f"{len(cannot)} agents' context room cannot be judged: "), text
        assert all(l in text for l in cannot) and sized not in text, text
        assert note.locator("a").count() == len(cannot) and not unlinked_agents(page)
        row = lambda label: page.locator("#line-agents > li").filter(has=page.locator(f'a[href="/agent/{label}"]'))
        assert row(unsized).locator(".line-unjudged-mark").is_visible()
        assert row(sized).locator(".line-unjudged-mark").count() == 0
        assert page.locator("#line-agents .line-unjudged-mark").count() == len(cannot)
        cell = row(unsized).locator(".line-context").inner_text()
        assert "412k tokens used, measured" in cell and "window size not known" in cell and "%" not in cell, cell
        assert "Context not known" in row(stopped).locator(".line-context").inner_text()
        # The 90% rule is unchanged: a measured fill under it carries no mark.
        assert "40% · 40 of 100 tokens, measured" in row(sized).locator(".line-context").inner_text()
        # The measurement source shows only from the fixed list.
        assert row(sized).locator(".line-context").get_attribute("title") == "Measured from the Claude transcript"
        assert row(unsized).locator(".line-context").get_attribute("title") is None
        assert "PRIVATE-SOURCE" not in page.content()
        # CAIRN-884: a size that a stated rule gives is marked with its rule.
        assumed = row(sized).locator(".line-assumed")
        assert assumed.inner_text() == "window size assumed" and assumed.get_attribute("title") == rule
        page.set_viewport_size({"width": 390, "height": 844})
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        assert row(unsized).locator(".line-unjudged-mark").is_visible()
        page.screenshot(path=str(seed.directory / "line-unjudged-390.png"))
        # A stopped member leaves the count without a reload.
        seed.sql(f"UPDATE cairn.agent_session SET stopped=true WHERE agent_id='{members[stopped]}'")
        page.wait_for_function("n => document.querySelectorAll('#line-agents .line-unjudged-mark').length === n",
                               arg=len(cannot) - 1, timeout=35000)
        assert stopped not in note.inner_text()
        assert row(stopped).count() == 0
        seed.sql(f"UPDATE cairn.agent_session SET stopped=false WHERE agent_id='{members[stopped]}'")
        # With every member measured the line shows nothing. The page above
        # took many updates within the rolling minute of its stream budget, so
        # a fresh client, its own stream, shows this state once the server
        # carries it.
        for label in online:
            windows[members[label]] = dict(used_tokens=40, window_tokens=100, measured_at=measured, compactions=1)
        # CAIRN-865: a store that keeps no compaction count shows no 0.
        windows[members[sized]].update(compactions=0, compactions_unknown=True)
        observations.write_text(json.dumps(windows))
        deadline = time.monotonic() + 35
        while any(a["context"].get("used") is None or (a["label"] == sized and not a["context"].get("compactions_unknown"))
                  for a in agents()):
            assert time.monotonic() < deadline, ("not every member measured", [(a["label"], a["context"]) for a in agents()])
            time.sleep(0.5)
        fresh = page.context.new_page()
        try:
            fresh.set_viewport_size({"width": 1280, "height": 900})
            fresh.goto(url + "/line/campaign%3Asearch-rework")
            fresh.locator("#line-agents > li").first.wait_for()
            assert fresh.locator("#line-unjudged").is_hidden()
            assert fresh.locator("#line-agents .line-unjudged-mark").count() == 0
            cell = fresh.locator("#line-agents > li").filter(has=fresh.locator(f'a[href="/agent/{sized}"]')).locator(".line-context")
            assert cell.get_by_text("Compactions unknown", exact=True).count() == 1
            assert "0 compactions" not in cell.inner_text()
        finally:
            fresh.close()
    finally:
        observations.write_text(originals)
        page.set_viewport_size({"width": 390, "height": 844})


def inspect_line_stopped_figure(seed, context, url):
    """CAIRN-866/893: a member that stops keeps, on its offline row, the last
    figure that the window observation still holds, plain: no meter, no
    mark, not counted. It goes when the reader drops it. Each page here is a
    new stream, so that earlier steps do not spend its traffic budget."""
    observations = seed.directory / "windows.json"
    originals = observations.read_text()
    member, label = seed.sql("""SELECT s.agent_id, 'agent-'||s.ordinal FROM cairn.agent_session s
        JOIN fixture_station f ON f.id=s.agent_id WHERE f.campaigns ? 'search-rework'
        AND NOT s.stopped ORDER BY s.ordinal LIMIT 1""").split("|")
    line = "campaign:search-rework"
    measured = (datetime.now(timezone.utc) - timedelta(minutes=2)).isoformat()
    windows = json.loads(originals)
    windows[member] = dict(used_tokens=95, window_tokens=100, measured_at=measured, compactions=0)
    observations.write_text(json.dumps(windows))
    figure = "95% · 95 of 100 tokens, measured"
    pages = []
    try:
        page = context.new_page()
        pages.append(page)
        page.set_viewport_size({"width": 1280, "height": 900})
        page.goto(url + "/line/campaign%3Asearch-rework")
        live = page.locator("#line-agents > li").filter(has=page.locator(f'a[href="/agent/{label}"]'))
        # The figure is on the live row before the member stops.
        live.locator(".line-context").filter(has_text=figure).wait_for(timeout=35000)
        seed.sql(f"UPDATE cairn.agent_session SET stopped=true WHERE agent_id='{member}'")
        offline = page.locator("#line-offline li, #line-offline-open > li").filter(
            has_text=re.compile(rf"(^|\s){re.escape(label)} ·"))
        last = offline.locator(".line-last-known").filter(has_text="Last known context: " + figure)
        try:
            last.wait_for(state="attached", timeout=35000)
        except Exception:
            body = page.request.get(url + "/api/swarm/line?id=" + line).json()["line"]
            raise AssertionError(("stopped member's figure", label,
                                  [o for o in body.get("offline", []) if o["label"] == label],
                                  page.locator("#line-offline, #line-offline-open").all_text_contents()))
        assert live.count() == 0
        assert offline.locator("meter, .line-unjudged-mark, .line-assumed").count() == 0
        assert label not in page.locator("#line-unjudged").inner_text()
        # It goes when the reader no longer reports it.
        windows.pop(member)
        observations.write_text(json.dumps(windows))
        deadline = time.monotonic() + 35
        while any(o.get("context") for o in page.request.get(url + "/api/swarm/line?id=" + line).json()["line"].get("offline", [])
                  if o["label"] == label):
            assert time.monotonic() < deadline, "the figure stayed after the reader dropped it"
            time.sleep(0.5)
        # A fresh client, so that the stream budget of the first page plays
        # no part, shows the row without the figure.
        page = context.new_page()
        pages.append(page)
        page.goto(url + "/line/campaign%3Asearch-rework")
        offline = page.locator("#line-offline li, #line-offline-open > li").filter(
            has_text=re.compile(rf"(^|\s){re.escape(label)} ·"))
        offline.first.wait_for(state="attached", timeout=35000)
        assert offline.locator(".line-last-known").count() == 0
    finally:
        seed.sql(f"UPDATE cairn.agent_session SET stopped=false WHERE agent_id='{member}'")
        observations.write_text(originals)
        for page in pages:
            page.close()


def inspect_station(seed, context, url):
    page = context.new_page()
    try:
        page.goto(url + "/line/campaign%3Asearch-rework")
        station_link = page.locator("#line-agents a[href^='/agent/']").first
        label = station_link.inner_text()
        station_link.click()
        page.locator("#station-name").get_by_text(label, exact=True).wait_for()
        write = page.get_by_role("button", name="Write to " + label)
        page.locator("html[data-store-ready=true]").wait_for()
        assert write.is_enabled()
        # Owner decision 3: no control reads "needs a decision of the owner".
        assert "decision of the owner" not in page.locator("#station-screen").inner_text()
        page.get_by_role("heading", name="Requests to you", exact=True).wait_for()
        for width, height in [(1280, 800), (390, 844)]:
            page.set_viewport_size({"width":width, "height":height})
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            assert page.get_by_role("heading", name="Works on").bounding_box()["y"] < height
            if width == 390:
                assert page.get_by_role("heading", name="Holds", exact=True).bounding_box()["y"] < height - 60
            page.screenshot(path=str(seed.directory / f"station-{width}.png"))
        write.click()
        # A link inside a form would drop the draft when it is followed.
        assert page.locator("#station-form a[data-agent]").count() == 0
        page.get_by_label("Summary", exact=True).fill("Station test request")
        body = "Only the selected Station message contains these words."
        page.get_by_label("Message", exact=True).fill(body)
        page.get_by_role("button", name="Send", exact=True).click()
        row = page.locator("#station-inbox li").filter(has_text="Station test request · sent, not yet seen")
        row.wait_for()
        assert body not in page.content()
        mode = seed.directory / "mode"
        mode.write_text("duplicate")
        page.locator("#station-availability:text-matches('Census not valid')").wait_for()
        assert write.is_disabled()
        row.get_by_role("button", name="Read this message").click()
        page.get_by_text(body, exact=True).wait_for()
        page.locator("#station-reader button").click()
        assert body not in page.content()
        mode.write_text("")
        page.wait_for_function("() => !document.querySelector('#station-buttons button').disabled")
        page.locator("#station-inbox button:enabled", has_text=re.compile("Cancel this (delivery|request)")).first.click()
        form = page.locator("#station-form")
        form.get_by_text("Recipient: " + label, exact=False).wait_for()
        form.get_by_label("Reason", exact=True).fill("Fixture delivery no longer needed")
        form.get_by_role("button", name="Confirm cancellation").click()
        page.locator("#station-result").get_by_text("Cancelled.", exact=True).wait_for()
        write.click()
        page.get_by_label("Kind", exact=True).select_option("notice")
        page.get_by_label("Summary", exact=True).fill("Station test notice")
        page.get_by_label("Message", exact=True).fill("First notice body")
        page.get_by_role("button", name="Send", exact=True).click()
        page.locator("#station-inbox").get_by_text("Station test notice · sent, not yet seen", exact=True).wait_for()
        page.locator("#station-buttons").get_by_role("button", name="Replace my earlier notice").click()
        form.get_by_label("Earlier notice", exact=True).select_option(label="Station test notice")
        form.get_by_label("Summary", exact=True).fill("Revised Station notice")
        form.get_by_label("Message", exact=True).fill("Revised notice body")
        form.get_by_role("button", name="Replace notice", exact=True).click()
        page.locator("#station-inbox").get_by_text("Revised Station notice · sent, not yet seen", exact=True).wait_for()
        # Put an open ledger item and an outgoing notice on the chosen Station.
        assert re.fullmatch(r"agent-\d+", label)
        agent = seed.sql(f"SELECT agent_id FROM cairn.agent_session WHERE 'agent-'||ordinal='{label}'")
        seed.sql(f"""INSERT INTO cairn.campaign_ledger_item(repo,campaign,kind,item_key,owner,status,summary,updated_by,due_at)
            VALUES ('fixture:plant','search-rework','hold','review-release','agent/{agent}','active','Review CAIRN-916','fixture',now());
            UPDATE cairn.agent_event e SET publisher='agent/{agent}',summary='Outgoing notice fixture'
            FROM fixture_del f WHERE f.i=1 AND e.event_id=f.event;
            INSERT INTO cairn.campaign_role_binding(repo,campaign,role_name,role_address,holder_principal)
            SELECT repo,campaign,'root','role/'||campaign||'/root',root_agent FROM cairn.agent_team_campaign
            WHERE repo='fixture:plant' AND campaign='search-rework';""")
        ledger = page.locator("#station-inbox li").filter(has_text="hold review-release")
        ledger.get_by_text("Review CAIRN-916", exact=True).wait_for()
        assert "active" in ledger.inner_text() and "Due " in ledger.inner_text()
        assert ledger.get_by_role("link", name="CAIRN-916").get_attribute("href").endswith("/CAIRN-916")
        sent = page.get_by_role("heading", name="Open deliveries from this agent").locator("+ ul")
        sent.get_by_text("Outgoing notice fixture", exact=True).wait_for()
        assert "notice to " in sent.inner_text()

        page.goto(url + "/line/campaign%3Asearch-rework")
        lead = page.get_by_role("button", name="Write to the lead", exact=True)
        lead.click()
        page.get_by_label("Kind", exact=True).select_option("notice")
        page.get_by_label("Summary", exact=True).fill("Line lead message")
        page.get_by_label("Message", exact=True).fill("Only the lead message reader displays this text.")
        page.get_by_role("button", name="Send", exact=True).click()
        page.locator("#line-result").get_by_text("Sent. Check the message envelope for receipt.", exact=True).wait_for()
        assert seed.sql("""SELECT routing_info->>'role_address' FROM cairn.agent_event
            WHERE repo='fixture:plant' AND summary='Line lead message'""") == "role/search-rework/root"
        msg = page.locator("#line-messages li").filter(has_text="Line lead message")
        msg.get_by_role("button", name="Read this message").click()
        reader = page.locator("#station-reader")
        reader.get_by_text("Only the lead message reader displays this text.", exact=True).wait_for()
        assert "pending" in reader.locator("#message-recipients").inner_text()
        reader.get_by_role("button", name="Close").click()
        assert "Only the lead message reader displays this text." not in page.content()
        page.goto(url + "/line/project%3Aorchard")
        page.locator("#line-agents a[href^='/agent/']").first.click()
        page.locator("html[data-store-ready=true]").wait_for()
        inspect_station_outside_campaign(seed, page)
        inspect_replies(seed, page, url)
        inspect_scoped_decision(seed, page, url)
        inspect_owner_decision(seed, page, url)
        inspect_request_cancel(seed, page, url)
        stopped = seed.sql("SELECT 'agent-'||ordinal FROM cairn.agent_session WHERE native_session_id='past-member-stop'")
        page.goto(url + "/agent/" + stopped)
        page.locator("#station-line:text-matches('Stopped session')").wait_for()
        assert "Last seen" in page.locator("#station-line").inner_text()
        assert page.locator("#station-line a[href^='/needs?row=']").count() == 1
    finally:
        page.close()


def keyboard_fill(page, label, text, form="#station-form"):
    page.locator(form).get_by_label(label, exact=True).focus()
    page.keyboard.type(text)


def keyboard_check(locator):
    locator.focus()
    locator.page.keyboard.press("Space")
    assert locator.is_checked()


def keyboard_press(locator):
    locator.focus()
    assert locator.evaluate("b => b === document.activeElement")
    locator.page.keyboard.press("Enter")


def inspect_station_outside_campaign(seed, page):
    """Owner decision 3 on the Station of an agent in no campaign: write,
    replace my notice, cancel one delivery and cancel a wait, each by keyboard,
    at 1280 px and at 390 px. Each changes exactly its one target."""
    label = page.locator("#station-name").inner_text()
    agent = seed.sql(f"SELECT agent_id FROM cairn.agent_session WHERE 'agent-'||ordinal='{label}'")
    assert seed.sql(f"""SELECT count(*) FROM cairn.agent_team_member
        WHERE member='agent/{agent}' AND active""") == "0"
    assert "decision of the owner" not in page.locator("#station-screen").inner_text()
    # A wait that this agent owns, on a request it sent.
    seed.sql(f"""INSERT INTO cairn.agent_wait(wait_uuid,collection,owner_principal,owner_agent_uuid,creation_execution_uuid,
            registration_destination,sensitivity_ceiling,profile_binding_id,predicate_kind,dependency_event_uuid,deadline,
            generation,reserved_notice_event_uuid,reserved_source_record_uuid)
        SELECT gen_random_uuid(),'fixture:plant',publisher,'{agent}',
            (SELECT execution_id FROM cairn.agent_session WHERE agent_id='{agent}'),'{{}}','shareable','seed',
            'request_response',event_id,now()+interval '1 day',
            (SELECT generation FROM cairn.retrieval_generation WHERE singleton),gen_random_uuid(),gen_random_uuid()
        FROM (SELECT e.event_id,'agent/{agent}' publisher FROM cairn.agent_event e
            WHERE e.repo='fixture:plant' AND e.kind='notice' ORDER BY e.event_id LIMIT 1) d""")
    form = page.locator("#station-form")
    result = page.locator("#station-result")
    for width, height in [(1280, 800), (390, 844)]:
        page.set_viewport_size({"width": width, "height": height})
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        page.wait_for_function("() => !document.querySelector('#station-buttons button').disabled")
        # Write: one notice to this agent.
        summary = f"Outside notice {width}"
        keyboard_press(page.get_by_role("button", name="Write to " + label))
        form.get_by_label("Kind", exact=True).select_option("notice")
        keyboard_fill(page, "Summary", summary)
        keyboard_fill(page, "Message", "Notice body outside a campaign")
        keyboard_press(form.get_by_role("button", name="Send", exact=True))
        result.get_by_text("Sent. Check the message envelope for receipt.", exact=True).wait_for()
        assert seed.sql(f"""SELECT count(*) FROM cairn.agent_event WHERE repo='fixture:plant'
            AND publisher='fixture-plant' AND summary='{summary}' AND destination_name='agent/{agent}'""") == "1"
        # Replace: only my own notice to this same agent.
        page.locator("#station-inbox").get_by_text(summary + " · sent, not yet seen", exact=True).wait_for()
        keyboard_press(page.locator("#station-buttons").get_by_role("button", name="Replace my earlier notice"))
        form.get_by_label("Earlier notice", exact=True).select_option(label=summary)
        keyboard_fill(page, "Summary", "Revised " + summary)
        keyboard_fill(page, "Message", "Revised body")
        keyboard_press(form.get_by_role("button", name="Replace notice", exact=True))
        page.locator("#station-inbox").get_by_text("Revised " + summary + " · sent, not yet seen", exact=True).wait_for()
        replaced = seed.sql(f"""SELECT string_agg(d.state||':'||d.code,',') FROM cairn.agent_delivery d
            JOIN cairn.agent_event e USING(event_id) WHERE e.summary='{summary}'""")
        assert replaced == "ignored:superseded", replaced
        # Cancel one delivery, after its preview.
        before = seed.sql(f"""SELECT string_agg(delivery_id::text||state,',' ORDER BY delivery_id) FROM cairn.agent_delivery
            WHERE consumer<>'agent/{agent}'""")
        cancel = page.locator("#station-inbox button:enabled", has_text=re.compile("Cancel this (delivery|request)")).first
        target = cancel.get_attribute("data-row").removeprefix("delivery/")
        keyboard_press(cancel)
        form.get_by_text("Recipient: " + label, exact=False).wait_for()
        form.get_by_text("Delivery " + target, exact=True).wait_for()
        keyboard_fill(page, "Reason", "Fixture delivery no longer needed")
        keyboard_press(form.get_by_role("button", name="Confirm cancellation"))
        result.get_by_text("Cancelled.", exact=True).wait_for()
        cancelled = seed.sql(f"SELECT state||':'||code FROM cairn.agent_delivery WHERE delivery_id='{target}'")
        assert cancelled.endswith(":operator_cancelled"), cancelled
        assert seed.sql(f"""SELECT string_agg(delivery_id::text||state,',' ORDER BY delivery_id) FROM cairn.agent_delivery
            WHERE consumer<>'agent/{agent}'""") == before
        page.screenshot(path=str(seed.directory / f"station-outside-{width}.png"))
    # Cancel the wait this agent owns, with the owner the page shows.
    wait = page.locator("#station-inbox button:enabled", has_text="Cancel this wait").first
    wait_id = wait.get_attribute("data-row").removeprefix("wait/")
    keyboard_press(wait)
    keyboard_press(form.get_by_role("button", name="Confirm cancellation"))
    result.get_by_text("Cancelled.", exact=True).wait_for()
    assert seed.sql(f"SELECT state FROM cairn.agent_wait WHERE wait_uuid='{wait_id}'") == "cancelled"
    # An ended delivery reads "Already ended" with its final state.
    ended = page.get_by_role("heading", name="Recently ended").locator("+ ul")
    # C8: a delivery that the owner cancelled reads so.
    assert "Already ended · cancelled by the owner" in ended.inner_text()


def inspect_owner_decision(seed, page, url):
    """Only an open decision that the owner owns reads "waiting on decision
    from owner", on Plant, Needs you, Line and the Station that waits on it."""
    root = seed.sql("""SELECT 'agent-'||s.ordinal FROM cairn.agent_team_campaign c JOIN cairn.agent_session s
        ON 'agent/'||s.agent_id=c.root_agent WHERE c.repo='fixture:plant' AND c.campaign='search-rework'""")
    seed.sql("""INSERT INTO cairn.campaign_ledger_item(repo,campaign,kind,item_key,owner,status,summary,updated_by)
        VALUES ('fixture:plant','search-rework','decision','owner-choice','fixture-plant','open','Choose the cutover day','fixture')""")
    page.goto(url + "/needs")
    row = page.locator("#need-list .need-row").filter(has_text="Choose the cutover day")
    row.get_by_role("link", name="Choose the cutover day").wait_for()
    row.get_by_role("link", name="Choose the cutover day").click()
    page.locator("#need-description").get_by_text("Decision owner", exact=True).wait_for()
    assert page.locator("#need-actions").inner_text().startswith("Write your decision to agent-")
    page.locator("#close-detail").click()
    for width, height in [(390, 844), (1280, 800)]:
        page.set_viewport_size({"width": width, "height": height})
        assert row.is_visible()
        page.screenshot(path=str(seed.directory / f"needs-owner-decision-{width}.png"))
    assert page.locator("#need-list .need-row").filter(has_text="Choose the cutover day").count() == 1
    page.goto(url + "/line/campaign%3Asearch-rework")
    gate = page.locator("#line-gates p").filter(has_text="Choose the cutover day")
    gate.wait_for()
    assert "waiting on decision from owner" in gate.inner_text()
    assert page.locator("#line-gates").inner_text().count("waiting on decision from owner") == 1
    page.goto(url + "/agent/" + root)
    page.locator("#station-work").get_by_text("waiting on decision from owner", exact=False).wait_for()
    seed.sql("DELETE FROM cairn.campaign_ledger_item WHERE item_key='owner-choice'")


def seed_request_to(seed, sender, recipient, summary):
    """One pending request of an online agent to another session's inbox."""
    return seed.sql(f"""WITH e AS (
            INSERT INTO cairn.agent_event(event_id,repo,publisher,kind,record_id,version,sensitivity,destination_type,destination_name,summary)
            SELECT gen_random_uuid(),'fixture:plant','agent/{sender}','request',record_id,version,'shareable','agent','agent/{recipient}','{summary}'
            FROM cairn.record_version WHERE repo='fixture:plant' LIMIT 1 RETURNING event_id)
        INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer,state,available_at)
        SELECT gen_random_uuid(),event_id,'agent/{recipient}','pending',now() FROM e RETURNING delivery_id""")


def delivery_states(seed):
    return dict(line.split("|") for line in seed.sql(
        "SELECT delivery_id||'|'||state||':'||coalesce(code,'') FROM cairn.agent_delivery").splitlines())


def inspect_stalled_request(seed, page, url):
    """A hidden alert survives navigation. Cancellation ends just its delivery."""
    recipient, sender = seed.sql("""SELECT f.id FROM fixture_station f
        WHERE f.state='idle' AND NOT EXISTS (SELECT 1 FROM cairn.agent_delivery d
        WHERE d.consumer='agent/'||f.id) ORDER BY f.key LIMIT 2""").splitlines()
    target = seed_request_to(seed, sender, recipient, "A pending fixture request")
    seed.sql(f"UPDATE cairn.agent_delivery SET available_at=now()-interval '2 hours' WHERE delivery_id='{target}'")
    page.set_viewport_size({"width": 1280, "height": 800})
    page.goto(url + "/needs#desk-maintenance")
    page.locator("html[data-store-ready=true]").wait_for()
    label = seed.sql(f"SELECT 'agent-'||ordinal FROM cairn.agent_session WHERE agent_id='{recipient}'")
    row = page.locator("#desk-maintenance-rows li[data-kind=Stalled]").filter(has_text=label)
    row.get_by_role("link", name="Review pending request").click()
    cancel = page.locator(f'#need-description button[data-cancel="{target}"]')
    cancel.wait_for()
    page.get_by_role("button", name="Hide on this browser").click()
    row.wait_for(state="detached")
    assert delivery_states(seed)[target] == "pending:"
    count = page.locator("header [data-needs-nav]").inner_text()
    page.goto(url)
    page.get_by_role("link", name=count, exact=True).first.wait_for()
    page.goto(url + "/needs#desk-maintenance")
    page.locator("#hidden-count").click()
    page.locator("#hidden-rows li").filter(has_text=label).locator("a[data-need]").click()
    page.get_by_role("button", name="Restore alert").click()
    row.wait_for()
    page.set_viewport_size({"width": 390, "height": 844})
    page.locator("html[data-store-ready=true]").wait_for()
    with page.expect_response(lambda res: "/api/swarm/needs/cancel-preview?" in res.url) as result:
        keyboard_press(cancel)
    response = result.value
    assert response.ok, (response.status, response.text())
    form = page.locator("#need-cancel")
    form.get_by_text("Delivery " + target, exact=True).wait_for()
    page.screenshot(path=str(seed.directory / "stalled-request-phone.png"))
    keyboard_fill(page, "Reason", "The fixture request is obsolete", form="#need-cancel")
    keyboard_press(form.get_by_role("button", name="Confirm cancellation"))
    page.locator("#detail-notice").get_by_text("Cancelled.", exact=True).wait_for()
    assert delivery_states(seed)[target] == "failed:operator_cancelled"


def inspect_turn_and_stalled_agents(seed, page, url):
    """CAIRN-872: Needs you shows an owner-turn row (host condition
    owner_turn_required) and stalled-agent rows (pending_starved and
    hold_stalled) from disposable state, without waiting for the real
    thresholds: the deliveries are dated back past them. Each row names its
    agent, age and action, and leaves the list without a reload once its
    cause is resolved.

    The server carries each row first (polled through the API, which names
    any missing row); the page then shows it through its stream. Each stream
    may send at most its rolling budget a minute, so a page that has taken
    many updates may wait up to about 75 s for the next one: the page waits
    90 s. The step opens its own page, so that earlier steps spend none of it."""
    page = page.context.new_page()
    try:
        _inspect_turn_and_stalled_agents(seed, page, url)
    finally:
        page.close()


def _inspect_turn_and_stalled_agents(seed, page, url):
    # Needs you groups stalled sessions of one line with the same cause into
    # one row. The stalled agents here share a line with no other session
    # that has inbox work, so each keeps a row of its own.
    turn, pending, held = seed.sql("""SELECT f.id FROM fixture_station f JOIN cairn.agent_session s ON s.agent_id=f.id
        WHERE f.state='idle' AND NOT s.stopped AND NOT EXISTS (SELECT 1 FROM cairn.agent_delivery d
        WHERE d.consumer='agent/'||f.id) AND NOT EXISTS (SELECT 1 FROM fixture_station g
          JOIN cairn.agent_session gs ON gs.agent_id=g.id AND NOT gs.stopped
          JOIN cairn.agent_delivery d ON d.consumer='agent/'||g.id AND d.state IN ('pending','leased')
          WHERE g.id<>f.id AND (g.campaigns ?| ARRAY(SELECT jsonb_array_elements_text(f.campaigns))
            OR jsonb_array_length(f.campaigns)=0 AND jsonb_array_length(g.campaigns)=0 AND g.project=f.project))
        ORDER BY f.key LIMIT 3""").splitlines()
    label = lambda agent: seed.sql(f"SELECT 'agent-'||ordinal FROM cairn.agent_session WHERE agent_id='{agent}'")
    sender = seed.sql("SELECT id FROM fixture_station WHERE state='working' ORDER BY key LIMIT 1")
    page.set_viewport_size({"width": 1280, "height": 800})
    page.goto(url + "/needs#desk-maintenance")
    page.locator("html[data-store-ready=true]").wait_for()
    page.evaluate("window.fixtureNoReload = 872")
    # An owner turn is current work. A stalled session whose inbox holds no
    # request that the owner could cancel is a diagnostic: Needs you keeps it
    # under Standing (swarm_factory_needs.go, "grouped diagnostics").
    section = {"Your turn": ("current", "#desk-maintenance-rows"), "Stalled": ("standing", "#standing-rows")}

    def row(kind, agent):
        return page.locator(f'{section[kind][1]} li[data-kind="{kind}"]').filter(
            has_text=re.compile(r"\b" + re.escape(agent) + r"\b"))

    def listed():
        needs = page.request.get(url + "/api/swarm/needs").json()["needs"]
        return [(name, r) for name in ("current", "standing") for r in needs.get(name) or []]

    def served(kind, agent, present=True):
        deadline = time.monotonic() + 35
        while any(name == section[kind][0] and r["kind"] == kind and r.get("agent") == agent
                  for name, r in listed()) != present:
            assert time.monotonic() < deadline, (kind, agent, "present" if present else "gone",
                                                 [(name, r["kind"], r.get("agent"), r["title"], r.get("members"))
                                                  for name, r in listed() if r.get("agent") == agent or r["kind"] == kind])
            time.sleep(0.5)

    def check(r, kind, agent, action, href, key_part):
        served(kind, agent)
        r.wait_for(timeout=90000)
        assert r.locator(".need-kind").inner_text() == kind, r.inner_text()
        assert agent in r.locator(".need-name").inner_text() and agent in r.locator(".need-meta").inner_text()
        assert r.locator(".need-meta time").count() == 1 and r.locator(".need-meta time").inner_text().strip()
        link = r.get_by_role("link", name=action, exact=True)
        assert link.count() == 1 and link.get_attribute("href") == href, (r.inner_html(), action, href)
        assert r.locator("a[data-need]").first.get_attribute("data-need").startswith(key_part)

    def gone(r, kind, agent):
        served(kind, agent, present=False)
        r.wait_for(state="detached", timeout=90000)
        assert page.evaluate("window.fixtureNoReload") == 872

    # The owner must take a turn: a waiting delivery and the host's observation.
    a = label(turn)
    seed_request_to(seed, sender, turn, "A fixture request behind an owner turn")
    seed.sql(f"""INSERT INTO cairn.agent_session_delivery_observation
        (agent_id,execution_id,database_generation,reporter,condition,scope,observed_at,received_at)
        SELECT agent_id,execution_id,database_generation,'fixture-872','owner_turn_required','session',now(),now()
        FROM cairn.agent_session WHERE agent_id='{turn}'""")
    check(row("Your turn", a), "Your turn", a, "Open session controls", f"/agent/{a}#station-controls", "turn:")
    page.screenshot(path=str(seed.directory / "needs-owner-turn.png"))
    seed.sql("DELETE FROM cairn.agent_session_delivery_observation WHERE reporter='fixture-872'")
    gone(row("Your turn", a), "Your turn", a)

    # Pending inbox work has stalled: an idle inbox past its 600-second threshold.
    b = label(pending)
    stale = seed.sql(f"""WITH e AS (
            INSERT INTO cairn.agent_event(event_id,repo,publisher,kind,record_id,version,sensitivity,destination_type,destination_name,summary)
            SELECT gen_random_uuid(),'fixture:plant','agent/{sender}','notice',record_id,version,'shareable','agent','agent/{pending}','A stalled fixture notice'
            FROM cairn.record_version WHERE repo='fixture:plant' LIMIT 1 RETURNING event_id)
        INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer,state,available_at)
        SELECT gen_random_uuid(),event_id,'agent/{pending}','pending',now()-interval '2 hours' FROM e RETURNING delivery_id""")
    # Standing opens from its summary once it has a row.
    served("Stalled", b)
    if not page.locator("#desk-maintenance").evaluate("d => d.open"):
        page.locator("#desk-maintenance > summary").click()
    standing = page.locator("#standing")
    standing.wait_for(timeout=90000)
    if not standing.evaluate("d => d.open"):
        standing.locator("> summary").click()
    check(row("Stalled", b), "Stalled", b, "Inspect session", f"/agent/{b}#station-inbox", "stalled:")
    # A hold past its 3600-second threshold, with no open tool call.
    c = label(held)
    hold = seed.sql(f"""WITH e AS (
            INSERT INTO cairn.agent_event(event_id,repo,publisher,kind,record_id,version,sensitivity,destination_type,destination_name,summary)
            SELECT gen_random_uuid(),'fixture:plant','agent/{sender}','notice',record_id,version,'shareable','agent','agent/{held}','A held fixture notice'
            FROM cairn.record_version WHERE repo='fixture:plant' LIMIT 1 RETURNING event_id)
        INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer,state,available_at,lease_id,lease_until)
        SELECT gen_random_uuid(),event_id,'agent/{held}','leased',now()-interval '2 hours',gen_random_uuid(),now()+interval '1 hour'
        FROM e RETURNING delivery_id""")
    check(row("Stalled", c), "Stalled", c, "Inspect session", f"/agent/{c}#station-inbox", "stalled:")
    page.set_viewport_size({"width": 390, "height": 844})
    for r in (row("Stalled", b), row("Stalled", c)):
        assert r.get_by_role("link", name="Inspect session", exact=True).is_visible()
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    page.screenshot(path=str(seed.directory / "needs-stalled-agents-390.png"))
    page.set_viewport_size({"width": 1280, "height": 800})
    for delivery, agent in ((stale, b), (hold, c)):
        seed.sql(f"""UPDATE cairn.agent_delivery SET state='handled',lease_id=NULL,lease_until=NULL,completed_at=now()
            WHERE delivery_id='{delivery}'""")
        gone(row("Stalled", agent), "Stalled", agent)


def inspect_request_cancel(seed, page, url):
    """Owner requirement owner-cancel-request, C1 to C8, on disposable stores.
    C4: a stopped recipient in no campaign holds one pending request that an
    online agent waits on and a separate pending notice. Only the request is
    cancelled; the row leaves the current list of Needs you, and its current
    count falls by one. Then a cancel from the record of another stopped
    session, at 390 px. Everything by keyboard."""
    stopped = seed.sql("SELECT agent_id FROM cairn.agent_session WHERE native_session_id='past-none'")
    label = seed.sql(f"SELECT 'agent-'||ordinal FROM cairn.agent_session WHERE agent_id='{stopped}'")
    # The seed keeps an inactive membership row for it: it is in no campaign.
    assert seed.sql(f"SELECT count(*) FROM cairn.agent_team_member WHERE member='agent/{stopped}' AND active") == "0"
    notice = seed.sql("SELECT delivery FROM fixture_del WHERE i=1999")
    assert seed.sql(f"SELECT e.kind||':'||d.state FROM cairn.agent_delivery d JOIN cairn.agent_event e USING(event_id) WHERE d.delivery_id='{notice}'") == "notice:pending"
    waiter = seed.sql("""SELECT id FROM fixture_station f JOIN cairn.agent_session s ON s.agent_id=f.id
        WHERE NOT s.stopped AND s.expires_at>now() ORDER BY f.key LIMIT 1""")
    target = seed_request_to(seed, waiter, stopped, "Fixture request to a stopped agent")

    def needs():
        return page.request.get(url + "/api/swarm/needs").json()["needs"]

    def stopped_row(rows):
        return [r for r in rows if r["kind"] == "Stopped" and r.get("agent") == label]

    deadline = time.time() + 20
    while not stopped_row(needs()["current"]):
        assert time.time() < deadline, "the stopped inbox did not become current"
        time.sleep(0.5)
    before_rows = needs()["current"]
    row = stopped_row(before_rows)[0]
    before = delivery_states(seed)

    page.set_viewport_size({"width": 1280, "height": 800})
    page.goto(url + "/needs?row=" + row["key"])
    page.locator("html[data-store-ready=true]").wait_for()
    cancel = page.locator(f'#need-description button[data-cancel="{target}"]')
    cancel.wait_for()
    assert page.locator("#need-description button[data-cancel]").count() == 1  # the notice has none
    keyboard_press(cancel)
    form = page.locator("#need-cancel")
    form.get_by_text("Delivery " + target, exact=True).wait_for()
    assert ("Cancel this request to " + label) in form.inner_text()
    # On a phone the detail is a dialog and each control is 44 px high.
    page.set_viewport_size({"width": 390, "height": 844})
    page.wait_for_function("() => document.getElementById('need-sheet').open")
    heights = form.locator("button").evaluate_all("bs => bs.map(b => b.getBoundingClientRect().height)")
    assert heights and min(heights) >= 44, heights
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    page.screenshot(path=str(seed.directory / "needs-cancel-form-390.png"))
    page.set_viewport_size({"width": 1280, "height": 800})
    page.wait_for_function("() => !document.getElementById('need-sheet').open")
    keyboard_fill(page, "Reason", "The owner no longer needs this", form="#need-cancel")
    keyboard_press(form.get_by_role("button", name="Confirm cancellation"))
    page.locator("#detail-notice").get_by_text("Cancelled.", exact=True).wait_for()
    # The outcome stays while the detail is drawn again (review R5).
    page.wait_for_timeout(2500)
    assert page.locator("#detail-notice").inner_text() == "Cancelled."
    after = delivery_states(seed)
    assert after[target] == "failed:operator_cancelled", after[target]
    assert after[notice] == "pending:", after[notice]
    assert {k: v for k, v in after.items() if k != target} == {k: v for k, v in before.items() if k != target}
    deadline = time.time() + 20
    while stopped_row(needs()["current"]):
        assert time.time() < deadline, "the row stayed in the current list"
        time.sleep(0.5)
    assert len(needs()["current"]) == len(before_rows) - 1
    page.screenshot(path=str(seed.directory / "needs-cancel-1280.png"))

    # C8: the record names the ending.
    page.goto(url + "/agent/" + label)
    ended = page.get_by_role("heading", name="Recently ended").locator("+ ul")
    ended.get_by_text("cancelled by the owner", exact=False).wait_for()

    # C1 on the record of another stopped session, at 390 px.
    other = seed.sql("SELECT agent_id FROM cairn.agent_session WHERE native_session_id='past-project'")
    other_label = seed.sql(f"SELECT 'agent-'||ordinal FROM cairn.agent_session WHERE agent_id='{other}'")
    second = seed_request_to(seed, waiter, other, "Second fixture request")
    before = delivery_states(seed)
    page.set_viewport_size({"width": 390, "height": 844})
    page.goto(url + "/agent/" + other_label)
    # A record is not a valid census screen, so data-store-ready stays false;
    # its control is enabled once the stream is fresh.
    button = page.locator(f'#station-inbox button[data-row="delivery/{second}"]')
    button.wait_for()
    page.wait_for_function(f"() => !document.querySelector('#station-inbox button[data-row=\"delivery/{second}\"]').disabled")
    keyboard_press(button)
    station_form = page.locator("#station-form")
    station_form.get_by_text("Delivery " + second, exact=True).wait_for()
    keyboard_fill(page, "Reason", "The owner no longer needs this")
    keyboard_press(station_form.get_by_role("button", name="Confirm cancellation"))
    page.locator("#station-result").get_by_text("Cancelled.", exact=True).wait_for()
    after = delivery_states(seed)
    assert after[second] == "failed:operator_cancelled", after[second]
    assert {k: v for k, v in after.items() if k != second} == {k: v for k, v in before.items() if k != second}
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    page.locator("#station-inbox").get_by_text("cancelled by the owner", exact=False).first.wait_for()
    page.screenshot(path=str(seed.directory / "record-cancel-390.png"))
    page.set_viewport_size({"width": 1280, "height": 800})


def seed_owner_request(seed, agent, summary):
    """One open request of an agent to the owner, which the agent waits on."""
    return seed.sql(f"""WITH e AS (
            INSERT INTO cairn.agent_event(event_id,repo,publisher,kind,record_id,version,sensitivity,destination_type,destination_name,summary)
            SELECT gen_random_uuid(),'fixture:plant','agent/{agent}','request',record_id,version,'shareable','agent','fixture-plant','{summary}'
            FROM cairn.record_version WHERE repo='fixture:plant' LIMIT 1 RETURNING event_id),
        d AS (INSERT INTO cairn.agent_delivery(delivery_id,event_id,consumer,state,available_at)
            SELECT gen_random_uuid(),event_id,'fixture-plant','pending',now() FROM e RETURNING delivery_id),
        w AS (INSERT INTO cairn.agent_wait(wait_uuid,collection,owner_principal,owner_agent_uuid,creation_execution_uuid,
                registration_destination,sensitivity_ceiling,profile_binding_id,predicate_kind,dependency_event_uuid,deadline,
                generation,reserved_notice_event_uuid,reserved_source_record_uuid)
            SELECT gen_random_uuid(),'fixture:plant','agent/{agent}','{agent}',
                (SELECT execution_id FROM cairn.agent_session WHERE agent_id='{agent}'),'{{}}','shareable','seed',
                'request_response',event_id,now()+interval '1 day',
                (SELECT generation FROM cairn.retrieval_generation WHERE singleton),gen_random_uuid(),gen_random_uuid() FROM e)
        SELECT e.event_id||' '||d.delivery_id FROM e,d""").split()


def check_reply(seed, event, delivery):
    """One response names the request as its cause; the sender stops waiting;
    the owner's delivery stays pending until it is acknowledged (AC-73, AC-94)."""
    assert seed.sql(f"""SELECT count(*)||':'||min(destination_name) FROM cairn.agent_event WHERE kind='response'
        AND causation_id='{event}' AND publisher='fixture-plant'""") == "1:" + seed.sql(
        f"SELECT publisher FROM cairn.agent_event WHERE event_id='{event}'")
    assert seed.sql(f"SELECT state FROM cairn.agent_delivery WHERE delivery_id='{delivery}'") == "pending"
    assert seed.sql(f"SELECT state FROM cairn.agent_wait WHERE dependency_event_uuid='{event}'") == "satisfied"


def inspect_replies(seed, page, url):
    """Reply by keyboard from Station at 390 px and from Needs you at 1280 px."""
    label = page.locator("#station-name").inner_text()
    agent = seed.sql(f"SELECT agent_id FROM cairn.agent_session WHERE 'agent-'||ordinal='{label}'")
    first = seed_owner_request(seed, agent, "Station reply request")
    second = seed_owner_request(seed, agent, "Needs reply request")
    page.set_viewport_size({"width": 390, "height": 844})
    row = page.locator("#station-buttons li").filter(has_text="Station reply request")
    row.wait_for()
    assert "waits for your reply" in row.inner_text()
    keyboard_press(row.get_by_role("button", name="Reply", exact=True))
    keyboard_fill(page, "Summary", "Station answer")
    keyboard_fill(page, "Message", "Answer from the Station.")
    keyboard_press(page.locator("#station-form").get_by_role("button", name="Send reply", exact=True))
    page.locator("#station-result").get_by_text("Replied.", exact=False).wait_for()
    check_reply(seed, *first)
    row.get_by_text("not yet acknowledged", exact=False).wait_for()
    assert row.get_by_role("button", name="Reply", exact=True).is_disabled() and "Already replied" in row.inner_text()
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    page.screenshot(path=str(seed.directory / "station-reply-390.png"))

    page.set_viewport_size({"width": 1280, "height": 800})
    page.goto(url + "/needs?row=sent%3A" + second[1])
    page.locator("html[data-store-ready=true]").wait_for()
    keyboard_press(page.locator("#reply-request:enabled"))
    keyboard_fill(page, "Summary", "Owner answer", form="#need-reply")
    keyboard_fill(page, "Message", "Go ahead with the cutover.", form="#need-reply")
    keyboard_press(page.locator("#need-reply").get_by_role("button", name="Review instruction"))
    preview = page.locator("#desk-confirm-reply:enabled")
    preview.wait_for()
    assert "Go ahead with the cutover." in page.locator(".desk-reply-preview").inner_text()
    keyboard_press(preview)
    page.locator("#detail-notice").get_by_text("Instruction recorded.", exact=False).wait_for()
    check_reply(seed, *second)
    page.locator("#reply-request:disabled").wait_for()
    page.locator("#need-actions").get_by_text("Already replied", exact=False).wait_for()
    replied = page.locator(f'#desk-maintenance-rows .need-row:has(a[data-need="sent:{second[1]}"]) .need-handoff')
    page.screenshot(path=str(seed.directory / "needs-reply-1280.png"))
    page.set_viewport_size({"width": 390, "height": 844})
    page.locator("#close-detail").click()
    page.locator("#desk-maintenance").evaluate("e => e.open = true")
    replied.get_by_text("replied, not yet acknowledged", exact=False).wait_for()
    page.screenshot(path=str(seed.directory / "needs-reply-390.png"))


def inspect_scoped_decision(seed, page, url):
    """CAIRN-1098: answer the second of two identical prompts with a scoped
    decision by keyboard, lose the response, check its receipt with the same
    request: exactly one decision is recorded, as an ordinary causal reply,
    and the delivery stays pending. The first prompt gets nothing."""
    agent = seed.sql("SELECT agent_id FROM cairn.agent_session WHERE NOT stopped ORDER BY ordinal LIMIT 1")
    first = seed_owner_request(seed, agent, "Approve the export plan?")
    second = seed_owner_request(seed, agent, "Approve the export plan?")
    page.set_viewport_size({"width": 1280, "height": 800})
    page.goto(url + "/needs?row=sent%3A" + second[1])
    page.locator("html[data-store-ready=true]").wait_for()
    keyboard_press(page.locator("#reply-request:enabled"))
    form = page.locator("#need-reply")
    keyboard_check(form.locator("#desk-mode-decision"))
    assert form.locator("#desk-decision").is_visible()
    assert not form.get_by_label("Summary").is_visible()
    keyboard_check(form.locator("#desk-choice-revise"))
    keyboard_press(form.get_by_role("button", name="Review instruction"))
    page.locator("#desk-reply-status").get_by_text("Give a reason to ask for a revision.").wait_for()
    keyboard_check(form.locator("#desk-choice-accept"))
    # Review c09-3800: the limit counts code points with visible feedback and
    # never shortens text; U+2028 and U+2029 are refused as line breaks.
    reason = form.locator("#desk-decision-reason")
    count = form.locator("#desk-decision-reason-count")
    status = page.locator("#desk-reply-status")
    code_points = "e => [...e.value].length"
    reason.focus()
    page.keyboard.insert_text("\U0001F680" * 150)
    assert reason.evaluate(code_points) == 150, reason.evaluate(code_points)
    count.get_by_text("150 of 280 characters.", exact=True).wait_for()
    page.keyboard.insert_text("\U0001F680" * 131)
    assert reason.evaluate(code_points) == 281
    count.get_by_text("281 of 280 characters: shorten by 1 before review.", exact=True).wait_for()
    assert reason.get_attribute("aria-invalid") == "true"
    keyboard_press(form.get_by_role("button", name="Review instruction"))
    status.get_by_text("Shorten the reason to 280 characters.", exact=True).wait_for()
    assert reason.evaluate(code_points) == 281, "the page shortened the reason"
    reason.focus()
    page.keyboard.press("Backspace")
    assert reason.evaluate(code_points) == 280
    count.get_by_text("280 of 280 characters.", exact=True).wait_for()
    assert reason.get_attribute("aria-invalid") == "false"
    for separator in ("\u2028", "\u2029"):
        reason.focus()
        page.keyboard.press("Control+A")
        page.keyboard.press("Backspace")
        page.keyboard.insert_text("first" + separator + "second")
        assert reason.get_attribute("aria-invalid") == "true"
        keyboard_press(form.get_by_role("button", name="Review instruction"))
        status.get_by_text("Write the reason as one line without leading or trailing spaces.", exact=True).wait_for()
        assert page.locator("#desk-confirm-reply").count() == 0
    reason.focus()
    page.keyboard.press("Control+A")
    page.keyboard.press("Backspace")
    page.keyboard.type("Plan matches the agreed scope.")
    keyboard_press(form.get_by_role("button", name="Review instruction"))
    send = page.locator("#desk-confirm-reply:enabled")
    send.wait_for()
    preview = page.locator(".desk-reply-preview").inner_text()
    assert "accept" in preview and "grants no authority" in preview, preview
    page.screenshot(path=str(seed.directory / "needs-decision-preview-1280.png"))
    lost, sent = [], []

    def lose(route):
        sent.append(json.loads(route.request.post_data))
        if lost:
            route.continue_()
            return
        lost.append(route.fetch().status)  # the store records it; the page never hears
        route.abort()

    page.route("**/api/swarm/needs/reply", lose)
    keyboard_press(send)
    page.locator("#desk-reply-status").get_by_text("Receipt unknown", exact=False).wait_for()
    assert lost == [200], lost
    keyboard_press(page.locator("#desk-confirm-reply:enabled"))
    page.locator("#detail-notice").get_by_text("Decision recorded as evidence.", exact=False).wait_for()
    page.unroute("**/api/swarm/needs/reply")
    assert len(sent) == 2 and sent[0] == sent[1] and "summary" not in sent[0], sent
    check_reply(seed, *second)
    # Replay the page's own request through the signed-in session: the route
    # and the store refuse each variant, and none writes a response.
    sent = sent[0]

    def post(body):
        return page.evaluate("""async body => {
            const auth = await (await fetch("/api/auth/session")).json();
            const res = await fetch("/api/swarm/needs/reply", {method: "POST", body,
                headers: {"Content-Type": "application/json", "X-CSRF-Token": auth.csrf_token}});
            return [res.status, (await res.json().catch(() => ({}))).error || ""];
        }""", body if isinstance(body, str) else json.dumps(body))

    assert post(sent) == [200, ""], post(sent)
    cases = {
        "first prompt's delivery": (dict(sent, key="sent:" + first[1], request_id=uid()), 409, "another request or revision"),
        "stale revision": (dict(sent, request_id=uid(), decision=dict(sent["decision"], revision=sent["decision"]["revision"] + 1)), 409, "another request or revision"),
        "out of set": (dict(sent, request_id=uid(), decision=dict(sent["decision"], choice="approve")), 400, "a decision is one of accept, revise, defer"),
        "conflicting retry": (dict(sent, decision=dict(sent["decision"], choice="defer")), 409, ""),
        "line separator": (dict(sent, request_id=uid(), decision=dict(sent["decision"], reason="first\u2028second")), 400, "one line"),
        "paragraph separator": (dict(sent, request_id=uid(), decision=dict(sent["decision"], reason="first\u2029second")), 400, "one line"),
        "281 rockets": (dict(sent, request_id=uid(), decision=dict(sent["decision"], reason="\U0001F680" * 281)), 400, "at most 280 characters"),
        # 280 supplementary characters pass validation; the request already has its decision.
        "280 rockets": (dict(sent, request_id=uid(), decision=dict(sent["decision"], reason="\U0001F680" * 280)), 409, "Already replied"),
        "second decision": (dict(sent, request_id=uid()), 409, "Already replied"),
    }
    for name, (body, status, words) in cases.items():
        got = post(body)
        assert got[0] == status and words in got[1], (name, got)
    malformed = json.dumps(dict(sent, request_id=uid(), decision=dict(sent["decision"], extra=1)))
    assert post(malformed)[0] == 400
    assert post('{"key":') [0] == 400
    assert seed.sql(f"SELECT count(*) FROM cairn.agent_event WHERE causation_id IN ('{first[0]}','{second[0]}')") == "1"
    assert seed.sql(f"""SELECT count(*)||':'||min(summary) FROM cairn.agent_event
        WHERE kind='response' AND causation_id='{second[0]}'""") == "1:Decision: accept"
    assert seed.sql(f"SELECT count(*) FROM cairn.agent_event WHERE causation_id='{first[0]}'") == "0"
    page.locator("#reply-request:disabled").wait_for()

    page.set_viewport_size({"width": 390, "height": 844})
    page.goto(url + "/needs?row=sent%3A" + first[1])
    page.locator("html[data-store-ready=true]").wait_for()
    keyboard_press(page.locator("#reply-request:enabled"))
    keyboard_check(page.locator("#need-reply #desk-mode-decision"))
    page.locator("#desk-decision").wait_for()
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    page.screenshot(path=str(seed.directory / "needs-decision-390.png"))
    keyboard_press(page.locator("#need-reply").get_by_role("button", name="Close draft"))


def inspect_factory_needs(seed, page, url, attention):
    response = page.request.get(url + "/api/swarm/needs").json()["needs"]
    assert {"current", "standing", "gates", "waiting", "panes", "decisions", "commitments"} <= set(response)
    decision = response["decisions"]
    preview = attention["decisions"]
    assert decision["count"] == len(decision["rows"])
    assert decision["rows"][:3] == preview["rows"]
    assert all(row["human_decision"] for row in decision["rows"])
    assert all(r["key"] != "decision:search-rework/decision/seed-4" for r in decision["rows"])
    assert response["standing"] and len({r["key"] for r in response["current"]}) == len(response["current"])
    for width, height, cap in [(1280, 800, 3), (390, 844, 2), (320, 568, 2)]:
        page.set_viewport_size({"width": width, "height": height})
        page.evaluate("window.scrollTo(0,0)")
        visible = page.locator("#plant-need-rows .need-row")
        count = min(cap, len(preview["rows"]))
        page.wait_for_function("n=>document.querySelectorAll('#plant-need-rows .need-row').length===n", arg=count)
        assert count and visible.first.bounding_box()["y"] < 600
        assert visible.locator("a").all_text_contents() == [row["title"] for row in preview["rows"][:count]]
        assert str(preview["count"]) in page.locator("#need-more").inner_text()
        visible.first.locator("a").click()
        page.locator("#detail-title").get_by_text(preview["rows"][0]["title"], exact=True).wait_for()
        assert page.url.startswith(url + "/needs?row=")
        assert page.locator("header nav [aria-current=page]").get_attribute("href") == "/needs"
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        if width <= 760:
            assert page.locator("#need-sheet").evaluate("d => d.matches(':modal') && d.contains(document.activeElement)")
            for key in ("Shift+Tab", "Tab", "Tab"):
                page.keyboard.press(key)
                assert page.locator("#need-sheet").evaluate("d => d.contains(document.activeElement)")
            page.keyboard.press("Escape")
            assert page.locator("#need-list a").first.evaluate("a=>a===document.activeElement")
        else:
            page.locator("#close-detail").click()
        page.screenshot(path=str(seed.directory / f"needs-{width}.png"))
        page.locator("#desk-maintenance > summary").click()
        page.locator("#standing-count").click()
        standing = page.locator("#standing-rows a[data-need]").first
        standing.click()
        page.locator("#need-detail").wait_for()
        page.locator("#close-detail").click()
        assert standing.evaluate("a=>a===document.activeElement")
        page.goto(url)
        page.locator("html[data-store-ready=true]").wait_for()
    page.locator("#plant-standing").click()
    page.wait_for_function("() => document.getElementById('desk-maintenance').open")
    assert page.locator("#desk-maintenance-rows").is_visible()
    sent = next(r for r in response["current"] if r["kind"] == "Sent to you")
    page.goto(url + "/needs#desk-maintenance")
    page.locator("html[data-store-ready=true]").wait_for()
    opener = page.locator(f'a[data-need="{sent["key"]}"]:visible').first
    opener.click()
    read = page.get_by_role("button", name="Read source request")
    read.wait_for()
    assert page.locator("#reply-request").is_enabled()
    body = "The selected delivery's message body."
    assert body not in page.content() + json.dumps(response)
    read.click()
    page.get_by_text(body, exact=True).wait_for()
    page.locator("#close-detail").click()
    assert body not in page.content()

    # A completed HTTP read can still be waiting to apply its JSON to the DOM.
    # Hold that step across closing the detail, then release it without a timer.
    page.evaluate("""() => {
        const readJSON = Response.prototype.json;
        Response.prototype.json = async function() {
            const result = await readJSON.call(this);
            if (new URL(this.url).pathname === '/api/swarm/needs/message') {
                Response.prototype.json = readJSON;
                await new Promise(resolve => window.releaseMessage = resolve);
            }
            return result;
        };
    }""")
    opener.click()
    read.click()
    page.wait_for_function("() => typeof window.releaseMessage === 'function'")
    page.locator("#close-detail").click()
    page.evaluate("() => { window.releaseMessage(); delete window.releaseMessage; }")
    assert body not in page.content()

    page.set_viewport_size({"width": 1280, "height": 800})
    opener.click()
    read.click()
    page.get_by_text(body, exact=True).wait_for()
    page.locator("#fresh").click()
    page.locator("#sign-out").click()
    page.locator("#login").wait_for()
    assert body not in page.content()
    page.goto(url + "/needs#token=" + TOKEN)
    page.locator("html[data-store-ready=true]").wait_for()
    page.locator("#desk-maintenance").evaluate("e => e.open = true")
    opener.click()
    page.locator("#ack-delivery:enabled").click()
    page.get_by_role("heading", name="This row has cleared").wait_for()
    assert seed.sql("SELECT d.state FROM cairn.agent_delivery d JOIN fixture_del f ON f.delivery=d.delivery_id WHERE f.i=2000") == "handled"
    assert page.request.get(url + "/api/swarm/needs/message", params={"key":sent["key"]}).status == 404
    page.goto(url)
    page.locator("html[data-store-ready=true]").wait_for()



def inspect_details(seed, page, url, census, frames):
    """Exercise the actual browser, computed styles, store and source failures."""
    page.set_viewport_size({"width": 390, "height": 844})
    for line in census["lines"]:
        item = page.locator('[data-line="' + line["id"] + '"]')
        words = item.locator(".counts").inner_text()
        states = [a["state"] for a in line["agents"]]
        for state in set(states):
            count = states.count(state)
            label = ("agent awaiting input" if count == 1 else "agents awaiting input") if state == "needs you" else state
            assert f"{count} {label}" in words
        assert item.locator(".marks .mark").count() == len(states)
        if line.get("also"):
            assert item.locator("a").first.get_attribute("href").startswith("/line/")
    assert (
        "2 helper conversations are counted as agents"
        in page.locator("#helper").inner_text()
    )
    for theme in ["light", "dark"]:
        page.emulate_media(color_scheme=theme)
        colors = page.evaluate("""() => { const d=getComputedStyle(document.documentElement);
          return Object.fromEntries(['bg','paper','ink','mute','line','amber','red'].map(k=>[k,d.getPropertyValue('--'+k).trim()])) }""")

        def lum(value):
            if len(value) == 4:
                value = "#" + "".join(2 * ch for ch in value[1:])
            s = [int(value[i : i + 2], 16) / 255 for i in (1, 3, 5)]
            a = [v / 12.92 if v <= 0.04045 else ((v + 0.055) / 1.055) ** 2.4 for v in s]
            return sum(v * w for v, w in zip(a, [0.2126, 0.7152, 0.0722]))

        for bg in ["bg", "paper"]:
            for fg in ["ink", "mute", "amber", "red", "line"]:
                a, b = sorted((lum(colors[bg]), lum(colors[fg])))
                assert (b + 0.05) / (a + 0.05) >= (3 if fg == "line" else 4.5), (
                    theme,
                    fg,
                    bg,
                )
        for selector in ["#legend .mark", "#bar .band"]:
            shapes = page.locator(
                selector
            ).evaluate_all("""els=>els.map(e=>{const s=getComputedStyle(e);
                return [s.transform,s.backgroundImage.replace(/rgba?\\([^)]+\\)/g,'color'),s.backgroundColor.includes('0, 0, 0, 0')].join('/')})""")
            assert len(set(shapes)) == 5, (theme, selector, shapes)
        assert page.locator(
            ".mark.working,.mark.idle,.mark.finished,.band.working,.band.idle,.band.finished"
        ).evaluate_all(r"""marks => marks.length > 0 && marks.every(mark => {
          const [r,g,b] = getComputedStyle(mark).color.match(/\d+/g);
          return r===g && g===b;
        })""")
    # Tab through the actual controls and ensure neither sticky bar covers focus.
    page.locator("header a").first.focus()
    controls = page.locator("a:visible,button:visible,input:visible")
    visible = controls.count()
    visited = set()
    for position in range(visible):
        info = page.evaluate("""() => {const e=document.activeElement,r=e.getBoundingClientRect(),
          at=document.elementFromPoint(r.left+r.width/2,r.top+r.height/2);
          return [e.textContent,e.href||e.id,r.width,r.height,e===at||e.contains(at),getComputedStyle(e).outlineStyle]}""")
        assert info[2] >= 24 and info[3] >= 24 and info[4], info
        if position:
            assert info[5] not in ("none", "hidden"), info
        # Several unanswered requests can link to the same sender. Count the
        # actual focus targets, even if their text and URL are identical.
        index = controls.evaluate_all("items => items.indexOf(document.activeElement)")
        assert index >= 0, info
        visited.add(index)
        page.keyboard.press("Tab")
    assert len(visited) == visible, (visible, visited)
    page.set_viewport_size({"width": 1280, "height": 800})
    page.evaluate("window.scrollTo(0,0)")
    # Keep focus/scroll while one row's actual counts change.
    target = page.locator('[data-line="project:orchard"] a')
    target.focus()
    y = page.evaluate("scrollY")
    seed.sql(
        "UPDATE cairn.agent_session SET stopped=true WHERE native_session_id='agent-4131'"
    )
    page.locator("#total:text-matches('99 agents online')").wait_for()
    assert (
        target.evaluate("e=>e===document.activeElement")
        and page.evaluate("scrollY") == y
    )
    seed.sql(
        "UPDATE cairn.agent_session SET stopped=false WHERE native_session_id='agent-4131'"
    )
    page.locator("#total:text-matches('100 agents online')").wait_for()
    # A text-only project name is allowed. Message bodies, task text, pane
    # titles, a credential-bearing name and collector diagnostics are not.
    seed.sql("""UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{project}',to_jsonb('<b>text only</b>'::text))
        WHERE native_session_id='agent-4131';
        UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{project}',to_jsonb('https://private-user@fixture.invalid'::text))
        WHERE native_session_id='agent-4132'""")
    page.get_by_text("<b>text only</b>", exact=True).wait_for()
    assert page.locator("#lines a b,#idle a b").count() == 0
    page.get_by_text("text withheld", exact=True).wait_for()
    uuid_marker = uid()
    seed.sql(
        f"UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{{project}}',"
        f"to_jsonb('test-{uuid_marker}'::text)) WHERE native_session_id='agent-4133'"
    )
    page.get_by_text("text withheld", exact=True).nth(1).wait_for()
    public = page.request.get(url + "/api/swarm/plant").json()
    assert any(
        line.get("withheld") and "name" not in line
        for line in public["census"]["lines"]
    )
    denied = [
        "PRIVATE-TASK",
        "PRIVATE-BOARD",
        "PRIVATE-COUNCIL",
        "PRIVATE-PROMPT",
        "PRIVATE-HELPER",
        "PRIVATE-MESSAGE",
        "PRIVATE-LEDGER",
        "PRIVATE-PANE",
        "PRIVATE-COLLECTOR",
        "private-user",
        uuid_marker,
        TOKEN,
    ]

    def privacy():
        surfaces = (
            page.title()
            + page.locator("body").aria_snapshot()
            + page.content()
            + page.url
            + page.evaluate("JSON.stringify([localStorage,sessionStorage])")
        )
        assert not any(
            v
            in surfaces
            + json.dumps(public)
            + json.dumps(frames)
            + (seed.directory / "host.log").read_text()
            for v in denied
        )
        assert "herdr agent focus" not in page.locator("body").inner_text()
        assert "cairn " not in page.locator("body").inner_text()

    privacy()
    for asset in (ROOT / "tests/fixtures/swarm_ui").iterdir():
        if asset.is_file():
            contents = asset.read_bytes()
            assert not any(marker.encode() in contents for marker in denied), asset.name
    seed.sql("""UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{project}',to_jsonb('orchard'::text))
        WHERE native_session_id IN ('agent-4131','agent-4132','agent-4133')""")
    # This working session has a waiting delivery. Its owner-turn state must
    # now come from the store independently of its pane's working status.
    seed.sql("""INSERT INTO cairn.agent_session_delivery_observation
        (agent_id,execution_id,database_generation,reporter,condition,scope,observed_at,received_at)
        SELECT agent_id,execution_id,database_generation,'fixture','owner_turn_required','session',now(),now()
        FROM cairn.agent_session WHERE native_session_id='agent-4103'""")
    page.get_by_text("5 agents awaiting input", exact=True).wait_for()
    # The two reader failures are injected independently. The store still changes while
    # panes are down, and a live socket still sends keep-alives during SQL failure.
    mode = seed.directory / "mode"
    mode.write_text("panes")
    page.locator("#pane-note:text-matches('Pane state unavailable')").wait_for()
    failed_panes = page.request.get(url + "/api/swarm/plant").json()["census"]
    assert failed_panes["states"].get("needs you", 0) == 0
    seed.sql(
        "DELETE FROM cairn.agent_session_delivery_observation WHERE reporter='fixture'"
    )
    seed.sql(
        "UPDATE cairn.agent_session SET stopped=true WHERE native_session_id='agent-4131'"
    )
    page.locator("#total:text-matches('99 agents online')").wait_for()
    mode.write_text("both")
    page.locator("html[data-store-ready=false]").wait_for(timeout=10000)
    page.locator("#view[data-stale=true] .plant-only .last-good").first.wait_for()
    assert page.locator("#bar").is_hidden()
    first = len(frames)
    page.wait_for_timeout(11000)
    assert any(kind == "alive" for kind, data in frames[first:])
    failed_ticks = [
        tick for kind, data in frames[first:]
        if kind == "tick" and (tick := json.loads(data))["store"] != "live"
    ]
    assert failed_ticks, frames[first:]
    # A failed read retains the time of the last successful observation.
    observed = {tick["db_observed_at"] for tick in failed_ticks}
    assert len(observed) == 1
    last_read = datetime.fromisoformat(observed.pop())
    assert all(last_read < datetime.fromisoformat(tick["server_time"]) for tick in failed_ticks)
    assert page.locator("html").get_attribute("data-store-ready") == "false"
    privacy()
    mode.write_text("panes")
    page.locator("html[data-store-ready=true]").wait_for()
    assert "Pane state unavailable" in page.locator("#pane-note").inner_text()
    mode.write_text("")
    page.locator("#pane-note:text-matches('Finished means')").wait_for()
    seed.sql("UPDATE cairn.agent_session SET stopped=true")
    page.get_by_text("No agent is online", exact=True).wait_for()
    assert page.locator("#bar .band").count() == 0
    empty = page.request.get(url + "/api/swarm/plant").json()["census"]
    assert {line["id"] for line in empty["lines"]} == {
        "campaign:docs-refresh",
        "campaign:billing-export",
        "campaign:search-rework",
    }
    for line in empty["lines"]:
        before = next(
            original for original in census["lines"] if original["id"] == line["id"]
        )
        assert line["offline"] == before["offline"] + len(before["agents"]) + len(
            before.get("also", [])
        )
        assert line["queue"] == before["queue"]
        assert line["idle"] == (line["queue"] == 0 and line["name"] != "search-rework")
        assert (
            f"+{line['offline']} offline"
            in page.locator(f'[data-line="{line["id"]}"]').inner_text()
        )
    seed.sql(
        "UPDATE cairn.agent_session SET stopped=false WHERE agent_id IN (SELECT id FROM fixture_station)"
    )
    page.locator("#total:text-matches('100 agents online')").wait_for()
    # A lost stream preserves navigation and removes store readiness until a
    # successful read in the reconnecting browser's epoch.
    page.route("**/api/swarm/stream*", lambda route: route.abort())
    (seed.directory / "disconnect").write_text("layout-browser")
    page.locator("#fresh:text-matches('Not live')").wait_for(timeout=15000)
    page.locator('[data-line="project:orchard"] a').click()
    page.locator("#line-name:text-is('orchard')").wait_for()
    page.go_back()
    page.unroute("**/api/swarm/stream*")
    page.locator("html[data-store-ready=true]").wait_for(timeout=20000)
    # Five deliberately all-idle project lines share the idle block.
    names = ["lantern", "kestrel", "quarry", "meadow", "granite"]
    for name in names:
        for agent_id in seed.sql(
            "select id from fixture_station where project='" + name + "'"
        ).splitlines():
            seed.host_facts["Panes"][agent_id]["agent_status"] = "idle"
    (seed.directory / "panes.json").write_text(json.dumps(seed.host_facts))
    for name in names:
        page.locator('#idle [data-line="project:' + name + '"]').wait_for()
        assert page.locator('#lines [data-line="project:' + name + '"]').count() == 0
    for item in page.locator("#idle li").all():
        n = item.locator(".mark").count()
        assert n and str(n) + " idle" in item.locator(".counts").inner_text()
    # The 60-second idle period includes both successful observations and pings.
    changes = page.evaluate("""async () => {let n=0;const o=new MutationObserver(rs=>n+=rs.length);
        for(const e of document.querySelectorAll('[role=status],[aria-live]'))o.observe(e,{subtree:true,childList:true,characterData:true});
        await new Promise(resolve=>setTimeout(resolve,60000));o.disconnect();return n}""")
    assert changes == 0
    check_readiness(page.context, url, census)


def read_budget(seed):
    dsn = seed.dsn + " user=plant_reader application_name=cairn-swarm-plant"
    env = dict(
        seed.env,
        CAIRN_TEST_DATABASE_URL=dsn,
        CAIRN_DATABASE_URL=dsn,
        CAIRN_PLANT_FIXTURE_DIR=str(seed.directory),
    )
    output = run(
        [
            "go",
            "test",
            "./cmd/cairn",
            "-run",
            "^TestPlantReadBudget$",
            "-count=1",
            "-v",
        ],
        env=env,
        cwd=ROOT,
    )
    print(
        re.search(r"N1 median_ms [^\n]+", output).group(),
        "load",
        os.getloadavg(),
        flush=True,
    )


def plan_and_backlog(seed):
    print("Full seed: 2000 pending deliveries", flush=True)
    read_budget(seed)
    dsn = seed.dsn + " user=plant_reader application_name=cairn-swarm-plant"
    env = dict(
        seed.env,
        CAIRN_TEST_DATABASE_URL=dsn,
        CAIRN_DATABASE_URL=dsn,
        CAIRN_PLANT_FIXTURE_DIR=str(seed.directory),
    )
    counts = []
    for n in (3, 30):
        if n == 30:
            seed.sql("""INSERT INTO cairn.agent_team_campaign(repo,campaign,root_agent)
            SELECT 'fixture:plant','scale-'||i,'fixture:root' FROM generate_series(1,27)i;
            INSERT INTO cairn.agent_team_member(repo,campaign,member,lead,role,assigned_by)
            SELECT 'fixture:plant','scale-'||i,'agent/'||id,'fixture:lead','worker','fixture'
            FROM generate_series(1,27)i CROSS JOIN fixture_station; ANALYZE;""")
        test = subprocess.run(
            [
                "go",
                "test",
                "./core",
                "-run",
                "^TestPlantProjectionPlans$",
                "-count=1",
                "-v",
            ],
            env=env,
            cwd=ROOT,
            capture_output=True,
            text=True,
        )
        print("Plan", n, test.stdout, flush=True)
        assert test.returncode == 0
        counts.append(int(re.search(r"Plant N1/N2/N9 SQL statements (\d+)", test.stdout).group(1)))
    assert counts[0] == counts[1]
    seed.sql("""DELETE FROM cairn.agent_team_campaign WHERE repo='fixture:plant' AND campaign LIKE 'scale-%';
      INSERT INTO cairn.agent_session(agent_id,execution_id,repo,owner,binding,native_session_id,visibility,
          database_generation,metadata,stopped)
      SELECT gen_random_uuid(),gen_random_uuid(),'fixture:plant','fixture','seed','old-'||i,'hosted',
          (SELECT generation FROM cairn.retrieval_generation WHERE singleton),'{}',true FROM generate_series(0,45)i;
      UPDATE cairn.agent_delivery d SET state='handled',completed_at=now()
        FROM fixture_del f WHERE f.delivery=d.delivery_id AND f.i>368 AND d.state='pending';
      UPDATE cairn.agent_delivery d SET consumer='agent/'||s.agent_id FROM fixture_del f,cairn.agent_session s
        WHERE f.delivery=d.delivery_id AND f.i<=362 AND s.repo='fixture:plant' AND s.native_session_id='old-'||mod(f.i,46);
      UPDATE cairn.agent_delivery d SET available_at=now()-interval '8 days' FROM fixture_del f
        WHERE f.delivery=d.delivery_id AND f.i<=354;
      UPDATE cairn.agent_delivery d SET available_at=now()-interval '40 days' FROM fixture_del f
        WHERE f.delivery=d.delivery_id AND f.i=1; ANALYZE;""")
    assert (
        seed.sql("""select count(*),count(distinct d.consumer),count(*) filter(where s.stopped),
        count(*) filter(where d.available_at<now()-interval '7 days') from cairn.agent_delivery d
        left join cairn.agent_session s on d.consumer='agent/'||s.agent_id
        where d.state='pending'""")
        == "368|52|362|354"
    )
    print(
        "CAIRN-874 (368 unresolved across 52 recipients, 362 stopped, 354 older than seven days)",
        flush=True,
    )
    read_budget(seed)


def budget_cases(seed, url, pw, scopes_only=False):
    browser = pw.chromium.launch()

    def counters():
        # pg_stat_statements counts actual calls. The timestamp and generation
        # query occurs exactly once per N1 read, including reads with no changes.
        vals = seed.sql("""SELECT (SELECT COALESCE(sum(calls),0) FROM pg_stat_statements
             WHERE userid='plant_reader'::regrole AND query LIKE 'SELECT transaction_timestamp(),generation,%'),
             COALESCE(sum(plan_user_time+plan_system_time+exec_user_time+exec_system_time),0)
             FROM pg_stat_kcache_detail WHERE rolname='plant_reader' AND top""").split(
            "|"
        )
        return int(vals[0]), float(vals[1])

    def server_bytes(names):
        flag = seed.directory / "sample"
        flag.touch()
        deadline = time.monotonic() + 5
        while flag.exists():
            if time.monotonic() > deadline:
                raise RuntimeError("server byte sample timed out")
            time.sleep(0.01)
        counts = json.loads((seed.directory / "traffic").read_text())
        return [counts.get(name, 0) for name in names]

    label = seed.sql("""SELECT 'agent-'||s.ordinal FROM fixture_station f
        JOIN cairn.agent_session s ON s.agent_id=f.id WHERE f.campaigns ? 'search-rework'
        AND NOT s.stopped ORDER BY s.ordinal LIMIT 1""")
    assert re.fullmatch(r"agent-\d+", label)
    campaign = "/line/campaign:search-rework"
    project = "/line/project:orchard"
    station = "/agent/" + label
    cases = [] if scopes_only else [
        ("no tab", []), ("one tab", ["/"]), ("idle", ["/"]),
        ("every read differs", ["/"]), ("five tabs", ["/"] * 5), ("reconnects", ["/"]),
    ]
    cases.extend([
        ("five scopes", ["/", campaign, project, station, "/capacity"]),
        ("mixed scopes", ["/", "/", "/", campaign, campaign]),
    ])
    try:
        for case, paths in cases:
            count = len(paths)
            scope_keys = [key for path, key in [
                (campaign, "campaign:search-rework"), (project, "project:orchard"),
                (station, "station:" + label),
            ] if path in paths]
            contexts = []
            pages = []
            names = []
            snapshots = []
            hellos = []
            observations = []
            for idx, path in enumerate(paths):
                ctx = browser.new_context()
                contexts.append(ctx)
                name = uid()
                names.append(name)
                ctx.add_cookies(
                    [dict(name="plant-fixture-client", value=name, url=url)]
                )
                page = ctx.new_page()
                pages.append(page)
                client = ctx.new_cdp_session(page)
                client.send("Network.enable")
                snapshots.append(0)
                hellos.append(0)
                observations.append(0)

                def frame(e, i=idx):
                    if e["eventName"] == "snapshot":
                        snapshots[i] += 1
                    if e["eventName"] == "tick" and json.loads(e["data"]).get(
                        "db_observed_at"
                    ):
                        observations[i] += 1
                    if e["eventName"] == "hello":
                        hellos[i] += 1

                client.on("Network.eventSourceMessageReceived", frame)
                page.goto(url + path + "#token=" + TOKEN)
                page.locator("html[data-store-ready=true]").wait_for(timeout=15000)
                first_bytes = server_bytes(names)[idx]
                print("initial bytes", case, idx, first_bytes, flush=True)
                assert 0 < first_bytes < 250000
            # Let any last subscriber grace period from the preceding case expire.
            if not count:
                time.sleep(3)
            for minute in range(4):
                before = counters()
                host_keys = ["panes", "windows", "prompts"]
                start_hosts = server_bytes(host_keys + scope_keys)
                start_db = observations.copy()
                start_b = server_bytes(names)
                start_s = snapshots.copy()
                start_h = hellos.copy()
                start = time.monotonic()
                changes = 0
                reconnects = 0
                while time.monotonic() - start < 60:
                    age = time.monotonic() - start
                    if case == "every read differs" and age >= changes * 3:
                        seed.sql(
                            "UPDATE cairn.agent_session SET metadata=jsonb_set(metadata,'{project}',to_jsonb('vary-"
                            + str(minute * 100 + changes)
                            + "'::text)) WHERE native_session_id=(SELECT key FROM fixture_station WHERE project='orchard' LIMIT 1)"
                        )
                        changes += 1
                    if (
                        case == "reconnects"
                        and reconnects < 5
                        and age >= 3 + reconnects * 11
                    ):
                        # A real EventSource error/reconnect, preserving this page's cursor.
                        (seed.directory / "disconnect").write_text(names[0])
                        reconnects += 1
                    ms = min(500, max(1, int((60 - age) * 1000)))
                    if pages:
                        pages[0].wait_for_timeout(ms)
                    else:
                        time.sleep(ms / 1000)
                after = counters()
                end_hosts = server_bytes(host_keys + scope_keys)
                deltas = [n - b for n, b in zip(end_hosts, start_hosts)]
                row = dict(
                    host_reads=deltas[:len(host_keys)],
                    scope_reads=dict(zip(scope_keys, deltas[len(host_keys):])),
                    observations=[n - b for n, b in zip(observations, start_db)],
                    case=case,
                    minute=minute,
                    reads=after[0] - before[0],
                    cpu=round(after[1] - before[1], 5),
                    bytes=[n - b for n, b in zip(server_bytes(names), start_b)],
                    snapshots=[n - b for n, b in zip(snapshots, start_s)],
                    reconnects=[n - b for n, b in zip(hellos, start_h)],
                )
                print("minute", json.dumps(row), flush=True)
                if minute:
                    limit = 5000 if case == "idle" else 200000
                    cpu_limit = {"five scopes": 6, "mixed scopes": 4}.get(case, 3 if count else 0)
                    assert row["reads"] <= (12 if count else 0) and row["cpu"] <= cpu_limit, row
                    if scope_keys:
                        assert 1 <= row["reads"] and all(1 <= n <= 12 for n in row["scope_reads"].values()), row
                        assert all(page.locator("html").get_attribute("data-store-ready") == "true" for page in pages), row
                    assert all(v <= limit for v in row["bytes"]), row
                    if not scope_keys:
                        assert row["host_reads"][1] <= 5 and row["host_reads"][2] == 0, row
                    if not count:
                        assert row["host_reads"] == [0, 0, 0], row
                    if case == "reconnects":
                        assert row["reconnects"] == [5] and row["snapshots"] == [5], row
                    if case == "idle":
                        assert (
                            row["reads"] >= 11
                            and row["observations"] == [row["reads"]]
                            and pages[0]
                            .locator("html")
                            .get_attribute("data-store-ready")
                            == "true"
                            and row["bytes"][0] > 0
                            and row["snapshots"] == [0]
                        ), row
                    if case == "every read differs":
                        assert 10 <= row["snapshots"][0] <= 12, row
            for ctx in contexts:
                ctx.close()
    finally:
        browser.close()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--output", type=Path, required=True)
    ap.add_argument(
        "--attempt-mix",
        type=int,
        nargs=3,
        required=True,
        metavar=("DIRECT", "DIGEST", "FAILED"),
    )
    ap.add_argument("--performance", action="store_true")
    ap.add_argument("--plans", action="store_true")
    ap.add_argument("--scope-budgets", action="store_true", help="Run the two five-tab AC-98 cases only")
    ap.add_argument("--decisions", action="store_true", help="Run the scoped decision check only (CAIRN-1098)")
    args = ap.parse_args()
    if min(args.attempt_mix) <= 0:
        ap.error("supply the three positive live attempt counts for this qualification")
    args.output.mkdir(mode=0o700, parents=True, exist_ok=False)
    with tempfile.TemporaryDirectory(prefix="plant-", dir=args.output) as scratch:
        with OwnedCluster.start(
            Path(scratch) / "pg",
            options="-c shared_preload_libraries=pg_stat_statements,pg_stat_kcache",
        ) as cluster:
            seed = Seed(cluster, args.output, args.attempt_mix)
            seed.build()
            url = seed.start()
            try:
                if args.plans:
                    plan_and_backlog(seed)
                with sync_playwright() as pw:
                    if args.decisions:
                        browser = pw.chromium.launch()
                        try:
                            page = browser.new_context(viewport={"width": 1280, "height": 800}).new_page()
                            page.goto(url + "/#token=" + TOKEN)
                            page.locator("html[data-store-ready=true]").wait_for()
                            inspect_scoped_decision(seed, page, url)
                        finally:
                            browser.close()
                    elif not args.plans and not args.scope_budgets:
                        inspect_browser(seed, url, pw, details=not args.performance)
                    if args.performance:
                        read_budget(seed)
                    if args.performance or args.scope_budgets:
                        budget_cases(seed, url, pw, scopes_only=args.scope_budgets)
            finally:
                (args.output / "stop").touch()
                seed.host.wait(timeout=20)
                if seed.host.returncode:
                    raise RuntimeError((args.output / "host.log").read_text()[-800:])
    print("Plant fixture passed", flush=True)


if __name__ == "__main__":
    main()
