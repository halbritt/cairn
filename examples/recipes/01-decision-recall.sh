#!/usr/bin/env bash
# Exercise Recipe 1 (Claude Code decision -> fresh Codex recall + wrong-collection failure)
# on a disposable local PostgreSQL cluster and Cairn API without starting model sessions.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
cli="$PWD/bin/cairn"
[[ -x "$cli" ]] || { echo 'Run make build first.' >&2; exit 1; }
command -v jq >/dev/null || { echo 'Install jq first.' >&2; exit 1; }
command -v python3 >/dev/null || { echo 'Install python3 first.' >&2; exit 1; }

unset CAIRN_DATABASE_URL
mkdir -p "$HOME/.cache"
demo=$(mktemp -d "$HOME/.cache/cairn-recipe1.XXXXXXXX")
export CAIRN_HOME="$demo/cairn-home"
mkdir -p "$CAIRN_HOME"
api=
cleanup() {
    if [[ -n $api ]]; then
        kill "$api" 2>/dev/null || true
        wait "$api" || true
    fi
    if "$cli" store stop >/dev/null 2>&1; then
        rm -rf -- "$demo"
    else
        echo "Check the demo store in $demo before removing it." >&2
        exit 1
    fi
}
trap cleanup EXIT
trap 'exit 1' INT TERM

collection="practice:orchard"
wrong_collection="practice:wrong-collection"
"$cli" store init >/dev/null
"$cli" profile create --name practice --repo "$collection" --destination hosted >/dev/null
"$cli" profile create --name wrong --repo "$wrong_collection" --destination hosted >/dev/null
"$cli" serve >"$demo/server.log" 2>&1 &
api=$!

for ((i=0; i<100; i++)); do
    if "$cli" agent --profile practice version >/dev/null 2>&1; then break; fi
    kill -0 "$api" 2>/dev/null || break
    sleep 0.1
done
"$cli" agent --profile practice version >/dev/null || { cat "$demo/server.log" >&2; exit 1; }

sock="$CAIRN_HOME/api.sock"
practice_token="$CAIRN_HOME/event-profiles/practice.token"
wrong_token="$CAIRN_HOME/event-profiles/wrong.token"

echo "1. Generate Claude Code and Codex MCP configs (memory-only, compact/2)."
"$cli" claude-config \
    --socket "$sock" --token-file "$practice_token" --repo "$collection" \
    --task orchard-practice --run claude-write --client-harness claude \
    --tool-profile compact/2 > "$demo/cairn-claude.json"

"$cli" codex-config \
    --socket "$sock" --token-file "$practice_token" --repo "$wrong_collection" \
    --codex-thread --client-harness codex --tool-profile compact/2 > "$demo/codex-mismatched.toml"

"$cli" codex-config \
    --socket "$sock" --token-file "$wrong_token" --repo "$wrong_collection" \
    --codex-thread --client-harness codex --tool-profile compact/2 > "$demo/codex-isolated.toml"

"$cli" codex-config \
    --socket "$sock" --token-file "$practice_token" --repo "$collection" \
    --codex-thread --client-harness codex --tool-profile compact/2 > "$demo/codex-fresh.toml"

echo "2. Exercise MCP stdio sessions: Claude Code write, retries, wrong-collection failures, and fresh Codex recall."
python3 - "$demo" <<'PY'
import contextlib
import json
import os
import pathlib
import select
import subprocess
import sys
import tomllib
import uuid

demo = pathlib.Path(sys.argv[1])
memory_tools = {
    "cairn_search",
    "cairn_pull",
    "cairn_pull_evidence",
    "cairn_remember",
    "cairn_prepare_note",
    "cairn_edit",
    "cairn_history",
    "cairn_assessments",
    "cairn_assess",
    "cairn_client_info",
}

@contextlib.contextmanager
def mcp_session(command, expected_tools=None):
    env = dict(os.environ, CAIRN_DATABASE_URL="host=/absent-mcp-client dbname=denied")
    env.pop("HOME", None)
    env.pop("CAIRN_HOME", None)
    proc = subprocess.Popen(
        command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        text=True, env=env,
    )
    req_id = 0

    def send(msg):
        proc.stdin.write(json.dumps(dict(jsonrpc="2.0", **msg)) + "\n")
        proc.stdin.flush()

    def request(method, params):
        nonlocal req_id
        req_id += 1
        send(dict(id=req_id, method=method, params=params))
        assert select.select([proc.stdout], [], [], 15)[0], f"{method} timed out"
        line = proc.stdout.readline()
        assert line, f"MCP exited during {method}"
        resp = json.loads(line)
        assert "error" not in resp, resp
        return resp["result"]

    def call_tool(name, arguments, meta=None, expect_error=False):
        params = dict(name=name, arguments=arguments)
        if meta:
            params["_meta"] = meta
        res = request("tools/call", params)
        assert res.get("isError", False) == expect_error, res
        text = res["content"][0]["text"]
        return text if expect_error else json.loads(text)

    try:
        init = request("initialize", dict(
            protocolVersion="2025-06-18", capabilities={},
            clientInfo=dict(name="cairn-recipe-check", version="1"),
        ))
        assert init["serverInfo"]["name"] == "cairn", init
        send(dict(method="notifications/initialized", params={}))
        tools = {t["name"] for t in request("tools/list", {})["tools"]}
        assert tools == memory_tools, tools
        if expected_tools is not None:
            assert expected_tools == tools, (expected_tools, tools)
        yield call_tool
    finally:
        proc.stdin.close()
        proc.wait(timeout=5)
    assert proc.returncode == 0, (proc.returncode, proc.stderr.read())

claude_srv = json.loads((demo / "cairn-claude.json").read_text())["mcpServers"]["cairn"]
decision_body = (
    "Orchard CSV exports must format all timestamps in UTC (RFC 3339 Z) "
    "so comparisons across time zones stay consistent."
)
save_req = str(uuid.uuid4())

with mcp_session([claude_srv["command"], *claude_srv["args"]]) as tool:
    info = tool("cairn_client_info", {})
    assert info["api"]["state"] == "available", info
    saved = tool("cairn_remember", dict(
        request_id=save_req, body=decision_body, kind="decision",
        scope="repository", shareable=True,
    ))
    retried = tool("cairn_remember", dict(
        request_id=save_req, body=decision_body, kind="decision",
        scope="repository", shareable=True,
    ))
    assert saved == retried, (saved, retried)
    conflict = tool("cairn_remember", dict(
        request_id=save_req, body="Changed body on reused request_id",
        kind="decision", scope="repository", shareable=True,
    ), expect_error=True)
    assert "IDEMPOTENCY_CONFLICT" in conflict, conflict
    print(f"   Claude Code saved {saved['record_id']} v{saved['version']} (retry + conflict verified).")

wrong_srv = tomllib.loads((demo / "codex-mismatched.toml").read_text())["mcp_servers"]["cairn"]
with mcp_session([wrong_srv["command"], *wrong_srv["args"]], set(wrong_srv["enabled_tools"])) as tool:
    denied = tool("cairn_search", dict(query="Orchard CSV exports"),
                  meta={"threadId": "codex-wrong-repo"}, expect_error=True)
    assert "AUTHORITY_DENIED" in denied, denied
    print("   Wrong-collection negative case 1 caught: AUTHORITY_DENIED.")

iso_srv = tomllib.loads((demo / "codex-isolated.toml").read_text())["mcp_servers"]["cairn"]
with mcp_session([iso_srv["command"], *iso_srv["args"]], set(iso_srv["enabled_tools"])) as tool:
    empty = tool("cairn_search", dict(query="Orchard CSV exports"),
                 meta={"threadId": "codex-isolated-repo"})
    assert empty["index"] == [], empty
    print("   Wrong-collection negative case 2 caught: isolated collection returned 0 matches.")

codex_srv = tomllib.loads((demo / "codex-fresh.toml").read_text())["mcp_servers"]["cairn"]
with mcp_session([codex_srv["command"], *codex_srv["args"]], set(codex_srv["enabled_tools"])) as tool:
    found = tool("cairn_search", dict(query="Orchard CSV exports"),
                 meta={"threadId": "codex-fresh-1"})
    assert len(found["index"]) == 1, found
    pulled = tool("cairn_pull", found["index"][0]["pull_arguments"],
                  meta={"threadId": "codex-fresh-1"})
    rec = pulled["selection"]["record"]
    assert rec["record_id"] == saved["record_id"], rec
    assert rec["version"] == saved["version"] == 1, rec
    assert rec["body"] == decision_body, rec
    print(f"   Fresh Codex pulled exact match: {rec['record_id']} v{rec['version']}.")
PY
echo "Recipe 1 local checks passed; disposable store will be removed on exit."
