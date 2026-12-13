#!/usr/bin/env bash
# Scripted Recipe 1 check (config generation + stdio JSON-RPC MCP on cain mcp)
# using a disposable PostgreSQL cluster and Cairn API. Does not launch live model sessions.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
cli="$PWD/bin/cairn"
[[ -x "$cli" ]] || { echo 'Run make build first.' >&2; exit 1; }
command -v jq >/dev/null || { echo 'Install jq first.' >&2; exit 1; }
command -v python3 >/dev/null || { echo 'Install python3 first.' >&2; exit 1; }
python3 -B -c 'import tomllib' 2>/dev/null || { echo 'Python 3.11+ with tomllib is required.' >&2; exit 1; }

unset CAIRN_DATABASE_URL PYTHONOPTIMIZE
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
        if [[ -n ${demo:-} && "$demo" == "$HOME/.cache/cairn-recipe1."* ]]; then
            rm -rf -- "$demo"
        fi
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

echo "1. Generate isolated Claude Code and Codex MCP configs (memory-only, compact/2)."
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

echo "2. Exercise scripted stdio MCP roles: write, retries, wrong-collection failures, and fresh recall."
python3 -B - "$demo" <<'PY'
import contextlib, json, os, pathlib, select, subprocess, sys, tomllib, uuid

demo = pathlib.Path(sys.argv[1])
memory_tools = {
    "cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_remember",
    "cairn_prepare_note", "cairn_edit", "cairn_history",
    "cairn_assessments", "cairn_assess", "cairn_client_info",
}

def require(cond, msg):
    if not cond:
        raise SystemExit(f"ASSERTION FAILED: {msg}")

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
        require(bool(select.select([proc.stdout], [], [], 15)[0]), f"{method} timed out")
        line = proc.stdout.readline()
        require(bool(line), f"MCP exited during {method}")
        resp = json.loads(line)
        require("error" not in resp, repr(resp))
        return resp["result"]

    def call_tool(name, arguments, meta=None, expect_error=False):
        params = dict(name=name, arguments=arguments)
        if meta:
            params["_meta"] = meta
        res = request("tools/call", params)
        require(res.get("isError", False) == expect_error, repr(res))
        text = res["content"][0]["text"]
        return text if expect_error else json.loads(text)

    try:
        init = request("initialize", dict(
            protocolVersion="2025-06-18", capabilities={},
            clientInfo=dict(name="cairn-recipe-stdio-check", version="1"),
        ))
        require(init["serverInfo"]["name"] == "cairn", repr(init))
        send(dict(method="notifications/initialized", params={}))
        tools = {t["name"] for t in request("tools/list", {})["tools"]}
        require(tools == memory_tools, repr(tools))
        if expected_tools is not None:
            require(expected_tools == tools, repr((expected_tools, tools)))
        yield call_tool
    finally:
        proc.stdin.close()
        proc.wait(timeout=5)
    require(proc.returncode == 0, repr((proc.returncode, proc.stderr.read())))

claude_srv = json.loads((demo / "cairn-claude.json").read_text())["mcpServers"]["cairn"]
nonce = uuid.uuid4().hex[:12]
decision_body = (
    "Orchard practice batch export policy for downstream table reconciliations "
    "across multi-region CSV pipelines: always normalize source timestamps before "
    "row comparisons, use UTC (RFC 3339 Z), delimit fields with '|', and name "
    f"outputs 'orchard_v4_{nonce}'."
)
save_req = str(uuid.uuid4())

with mcp_session([claude_srv["command"], *claude_srv["args"]]) as tool:
    info = tool("cairn_client_info", {})
    require(info["api"]["state"] == "available", repr(info))
    saved = tool("cairn_remember", dict(
        request_id=save_req, body=decision_body, kind="decision",
        scope="repository", shareable=True,
    ))
    require(set(saved.keys()) == {"record_id", "version", "request_id"}, repr(saved))
    retried = tool("cairn_remember", dict(
        request_id=save_req, body=decision_body, kind="decision",
        scope="repository", shareable=True,
    ))
    require(saved == retried, repr((saved, retried)))
    conflict = tool("cairn_remember", dict(
        request_id=save_req, body="Changed body on reused request_id",
        kind="decision", scope="repository", shareable=True,
    ), expect_error=True)
    require("IDEMPOTENCY_CONFLICT" in conflict, conflict)
    print(f"   Scripted Claude-config stdio MCP saved {saved['record_id']} v{saved['version']} (retry + conflict verified).")

wrong_srv = tomllib.loads((demo / "codex-mismatched.toml").read_text())["mcp_servers"]["cairn"]
with mcp_session([wrong_srv["command"], *wrong_srv["args"]], set(wrong_srv["enabled_tools"])) as tool:
    denied = tool("cairn_search", dict(query=f"orchard_v4_{nonce}"),
                  meta={"threadId": "codex-wrong-repo"}, expect_error=True)
    require("AUTHORITY_DENIED" in denied, denied)
    print("   Wrong-collection negative case 1 (stdio MCP) caught: AUTHORITY_DENIED.")

iso_srv = tomllib.loads((demo / "codex-isolated.toml").read_text())["mcp_servers"]["cairn"]
with mcp_session([iso_srv["command"], *iso_srv["args"]], set(iso_srv["enabled_tools"])) as tool:
    empty = tool("cairn_search", dict(query=f"orchard_v4_{nonce}"),
                 meta={"threadId": "codex-isolated-repo"})
    require(empty["index"] == [], repr(empty))
    print("   Wrong-collection negative case 2 (stdio MCP) caught: isolated collection returned 0 matches.")

codex_srv = tomllib.loads((demo / "codex-fresh.toml").read_text())["mcp_servers"]["cairn"]
with mcp_session([codex_srv["command"], *codex_srv["args"]], set(codex_srv["enabled_tools"])) as tool:
    found = tool("cairn_search", dict(query="Orchard practice batch export policy"),
                 meta={"threadId": "codex-fresh-1"})
    require(len(found["index"]) == 1, repr(found))
    preview = found["index"][0]
    require(nonce not in preview.get("summary", ""), repr(preview))
    require({"request_id", "receipt_id", "handle"} <= set(preview["pull_arguments"].keys()), repr(preview))
    pulled = tool("cairn_pull", preview["pull_arguments"],
                  meta={"threadId": "codex-fresh-1"})
    rec = pulled["selection"]["record"]
    require(rec["record_id"] == saved["record_id"], repr(rec))
    require(rec["version"] == saved["version"] == 1, repr(rec))
    require(rec["scope"]["repo"] == "practice:orchard", repr(rec))
    require(rec["sensitivity"] == "shareable", repr(rec))
    require(rec["body"] == decision_body and nonce in rec["body"], repr(rec))
    print(f"   Scripted fresh Codex-config stdio MCP pulled exact match: {rec['record_id']} v{rec['version']} (nonce {nonce}).")
PY
echo "Recipe 1 scripted stdio MCP checks passed (live model sessions not started); disposable store will be removed on exit."
