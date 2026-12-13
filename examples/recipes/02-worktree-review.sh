#!/usr/bin/env bash
# Scripted Recipe 2 check (config generation, 18-tool stdio tools/list probe, CLI
# messaging coordination, and isolated local Git worktrees) on disposable state.
# Does not launch live Claude Code or Codex model sessions.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
cli="$PWD/bin/cairn"
[[ -x "$cli" ]] || { echo 'Run make build first.' >&2; exit 1; }
for tool in jq git python3; do
    command -v "$tool" >/dev/null || { echo "Install $tool first." >&2; exit 1; }
done
python3 -B -c 'import tomllib' 2>/dev/null || { echo 'Python 3.11+ with tomllib is required.' >&2; exit 1; }

if [[ -n "${GIT_DIR:-}${GIT_WORK_TREE:-}${GIT_INDEX_FILE:-}${GIT_OBJECT_DIRECTORY:-}${GIT_ALTERNATE_OBJECT_DIRECTORIES:-}${GIT_COMMON_DIR:-}${GIT_CONFIG:-}${GIT_CONFIG_GLOBAL:-}${GIT_CONFIG_SYSTEM:-}${GIT_CONFIG_NOSYSTEM:-}${GIT_CONFIG_PARAMETERS:-}${GIT_CONFIG_COUNT:-}${GIT_TEMPLATE_DIR:-}${GIT_EXEC_PATH:-}${GIT_ALLOW_PROTOCOL:-}${GIT_SSH_COMMAND:-}" ]]; then
    echo 'Refusing inherited Git override environment variables.' >&2
    exit 1
fi
unset CAIRN_DATABASE_URL PYTHONOPTIMIZE

mkdir -p "$HOME/.cache"
demo=$(mktemp -d "$HOME/.cache/cairn-recipe2.XXXXXXXX")
export CAIRN_HOME="$demo/cairn-home"
mkdir -p "$CAIRN_HOME"
api=
impl_id=
impl_exec=
rev_id=
rev_exec=
seed_repo="$demo/orchard-seed"
impl_wt="$demo/orchard-impl"
review_wt="$demo/orchard-review"
cleanup() {
    if [[ -n $api ]] && kill -0 "$api" 2>/dev/null; then
        if [[ -n $impl_id && -n $impl_exec ]]; then
            "$cli" agents leave --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" >/dev/null 2>&1 || true
        fi
        if [[ -n $rev_id && -n $rev_exec ]]; then
            "$cli" agents leave --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" >/dev/null 2>&1 || true
        fi
        kill "$api" 2>/dev/null || true
        wait "$api" || true
    fi
    if "$cli" store stop >/dev/null 2>&1; then
        if [[ -n ${demo:-} && "$demo" == "$HOME/.cache/cairn-recipe2."* ]]; then
            for wt in "$impl_wt" "$review_wt"; do
                if [[ -d "$wt" && -d "$seed_repo/.git" ]]; then
                    git -C "$seed_repo" worktree remove --force "$wt" >/dev/null 2>&1 || true
                fi
            done
            rm -rf -- "$demo"
        fi
    else
        echo "Check the demo store and worktrees in $demo before removing them." >&2
        exit 1
    fi
}
trap cleanup EXIT
trap 'exit 1' INT TERM

collection="practice:orchard-review"
"$cli" store init >/dev/null
"$cli" profile create --name practice --repo "$collection" --destination hosted >/dev/null
"$cli" serve >"$demo/server.log" 2>&1 &
api=$!

for ((i=0; i<100; i++)); do
    if "$cli" agent --profile practice version >/dev/null 2>&1; then break; fi
    kill -0 "$api" 2>/dev/null || break
    sleep 0.1
done
"$cli" agent --profile practice version >/dev/null || { cat "$demo/server.log" >&2; exit 1; }

echo "1. Isolate Git config/hooks/templates/file-only transport and create external worktrees."
install -d -m 0700 "$demo/git-hooks" "$demo/git-template"
cat <<EOF > "$demo/gitconfig"
[user]
	name = Orchard Practice
	email = practice@orchard.example
[core]
	hooksPath = $demo/git-hooks
[init]
	templateDir = $demo/git-template
	defaultBranch = main
[protocol]
	allow = never
[protocol "file"]
	allow = always
[commit]
	gpgsign = false
[tag]
	gpgsign = false
EOF
export GIT_CONFIG_GLOBAL="$demo/gitconfig"
export GIT_CONFIG_SYSTEM=/dev/null
export GIT_CONFIG_NOSYSTEM=1
export GIT_TEMPLATE_DIR="$demo/git-template"
export GIT_ALLOW_PROTOCOL=file

origin_repo="$demo/orchard-origin.git"
git init --bare -q "$origin_repo"
git clone -q "$origin_repo" "$seed_repo" 2>/dev/null
printf '# Orchard disposable fixture\n' > "$seed_repo/README.md"
printf '__pycache__/\n*.pyc\n' > "$seed_repo/.gitignore"
git -C "$seed_repo" add README.md .gitignore
git -C "$seed_repo" commit -q -m "Initial Orchard fixture"
git -C "$seed_repo" push -q -u origin HEAD:main
base_sha=$(git -C "$seed_repo" rev-parse HEAD)
git -C "$seed_repo" worktree add -q -b impl/utc-export "$impl_wt" "$base_sha"
git -C "$seed_repo" worktree add -q --detach "$review_wt" "$base_sha"

for repo_dir in "$seed_repo" "$impl_wt" "$review_wt"; do
    [[ "$(git -C "$repo_dir" remote get-url origin)" == "$origin_repo" ]]
    [[ "$(git -C "$repo_dir" remote get-url --push origin)" == "$origin_repo" ]]
    [[ "$(git -C "$repo_dir" config --get core.hooksPath)" == "$demo/git-hooks" ]]
done
git -C "$impl_wt" ls-remote --heads origin >/dev/null

echo "2. Generate --messaging configs, probe 18-tool stdio MCP, and register sessions."
sock="$CAIRN_HOME/api.sock"
token="$CAIRN_HOME/event-profiles/practice.token"

"$cli" claude-config \
    --socket "$sock" --token-file "$token" --repo "$collection" \
    --task orchard-review --run claude-impl --client-harness claude \
    --tool-profile compact/2 --messaging > "$demo/cairn-claude.json"

"$cli" codex-config \
    --socket "$sock" --token-file "$token" --repo "$collection" \
    --codex-thread --client-harness codex \
    --tool-profile compact/2 --messaging > "$demo/codex-cairn.toml"

python3 -B - "$demo/cairn-claude.json" "$demo/codex-cairn.toml" <<'PY'
import json, os, pathlib, select, subprocess, sys, tomllib

def require(cond, msg):
    if not cond:
        raise SystemExit(f"ASSERTION FAILED: {msg}")

memory_tools = {
    "cairn_search", "cairn_pull", "cairn_pull_evidence", "cairn_remember",
    "cairn_prepare_note", "cairn_edit", "cairn_history",
    "cairn_assessments", "cairn_assess", "cairn_client_info",
}
session_tools = {
    "cairn_agents", "cairn_send", "cairn_inbox", "cairn_ack",
    "cairn_complete", "cairn_renew", "cairn_event_status",
}

claude_cfg = json.loads(pathlib.Path(sys.argv[1]).read_text())["mcpServers"]["cairn"]
require("--messaging" in claude_cfg["args"], repr(claude_cfg))
codex_cfg = tomllib.loads(pathlib.Path(sys.argv[2]).read_text())["mcp_servers"]["cairn"]
require("--messaging" in codex_cfg["args"], repr(codex_cfg))
require((memory_tools | session_tools) <= set(codex_cfg["enabled_tools"]), repr(codex_cfg["enabled_tools"]))

env = dict(os.environ, CAIRN_DATABASE_URL="host=/absent-mcp-client dbname=denied")
env.pop("HOME", None)
env.pop("CAIRN_HOME", None)
proc = subprocess.Popen(
    [claude_cfg["command"], *claude_cfg["args"]],
    stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, env=env,
)
try:
    proc.stdin.write(json.dumps({"jsonrpc": "2.0", "id": 1, "method": "initialize",
        "params": {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "probe", "version": "1"}}}) + "\n")
    proc.stdin.flush()
    require(bool(select.select([proc.stdout], [], [], 15)[0]), "initialize timed out")
    json.loads(proc.stdout.readline())
    proc.stdin.write(json.dumps({"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}) + "\n")
    proc.stdin.write(json.dumps({"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}}) + "\n")
    proc.stdin.flush()
    require(bool(select.select([proc.stdout], [], [], 15)[0]), "tools/list timed out")
    listed = {t["name"] for t in json.loads(proc.stdout.readline())["result"]["tools"]}
    require(listed == (memory_tools | session_tools | {"cairn_campaign"}), repr(listed))
finally:
    proc.stdin.close()
    proc.wait(timeout=5)
require(proc.returncode == 0, repr((proc.returncode, proc.stderr.read())))
PY

uuid() { cat /proc/sys/kernel/random/uuid; }
reg_impl=$("$cli" agents register --profile practice --repo "$collection" \
    --request-id "$(uuid)" --binding recipe-claude --native-session "$(uuid)" \
    --harness claude --project orchard --workspace "$impl_wt" \
    --task "Implement UTC export" --state busy --delivery-mode existing-session)
impl_id=$(jq -er .data.agent_id <<<"$reg_impl")
impl_exec=$(jq -er .data.execution_id <<<"$reg_impl")

reg_rev=$("$cli" agents register --profile practice --repo "$collection" \
    --request-id "$(uuid)" --binding recipe-codex --native-session "$(uuid)" \
    --harness codex --project orchard --workspace "$review_wt" \
    --task "Independent commit review" --state idle --delivery-mode existing-session)
rev_id=$(jq -er .data.agent_id <<<"$reg_rev")
rev_exec=$(jq -er .data.execution_id <<<"$reg_rev")

echo "3. Round 1 (CLI): scripted implementer commits seeded defect and sends pinned request."
cat <<'PY' > "$impl_wt/orchard_export.py"
from datetime import datetime, timezone, timedelta

def format_export_ts(dt: datetime) -> str:
    # Seeded defect: uses +02:00 offset instead of UTC Z.
    bad = dt.astimezone(timezone(timedelta(hours=2)))
    return bad.isoformat()
PY
cat <<'PY' > "$impl_wt/test_orchard_export.py"
import unittest
from datetime import datetime, timezone, timedelta
from orchard_export import format_export_ts

class ExportTest(unittest.TestCase):
    def test_utc_z_format(self):
        dt = datetime(2026, 12, 13, 10, 0, 0, tzinfo=timezone(timedelta(hours=-5)))
        self.assertEqual(format_export_ts(dt), "2026-12-13T15:00:00Z")

if __name__ == "__main__":
    unittest.main()
PY
git -C "$impl_wt" add orchard_export.py test_orchard_export.py
git -C "$impl_wt" commit -q -m "Add Orchard export formatter (seeded defect)"
git -C "$impl_wt" push -q origin HEAD:refs/heads/impl/utc-export
cand_sha=$(git -C "$impl_wt" rev-parse HEAD)

"$cli" agents resolve --profile practice --harness codex --project orchard \
    --workspace "$review_wt" | jq -e '.data | select(.state=="unique") | .resolution' > "$demo/res-r1.json"

cat <<EOF > "$demo/req-r1.txt"
Review pinned commit $cand_sha in isolated worktree $review_wt.
Verify git rev-parse HEAD == $cand_sha and clean git status --porcelain, then run:
python3 -B -m unittest discover -s . -p 'test_*.py'
EOF

send_r1=$("$cli" agent --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" \
    send --journal "$demo/journal-r1.json" --repo "$collection" --kind request \
    --stdin --shareable --resolution "$demo/res-r1.json" \
    --summary "Review Orchard commit $cand_sha" < "$demo/req-r1.txt")
send_r1_retry=$("$cli" agent --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" \
    send --journal "$demo/journal-r1.json" --repo "$collection" --kind request \
    --stdin --shareable --resolution "$demo/res-r1.json" \
    --summary "Review Orchard commit $cand_sha" < "$demo/req-r1.txt")
req1_event=$(jq -er .data.event_id <<<"$send_r1")
[[ "$req1_event" == "$(jq -er .data.event_id <<<"$send_r1_retry")" ]]
delivery_count=$("$cli" event-status --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" "$req1_event" | jq -er '.data.deliveries | length')
[[ "$delivery_count" == "1" ]]
echo "   Scripted implementer CLI dispatched $req1_event (idempotent retry kept 1 delivery)."

echo "4. Round 1 reviewer (CLI): catch stale HEAD, then catch seeded defect specifically."
"$cli" inbox next --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" > "$demo/claim-r1.json"
req1_body=$(jq -ec '.data.delivery.event.ref' "$demo/claim-r1.json" | \
    "$cli" agent --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" history | \
    jq -er '.data.versions[0].body')
[[ "$req1_body" == *"$cand_sha"* ]]

stale_head=$(git -C "$review_wt" rev-parse HEAD)
[[ "$stale_head" != "$cand_sha" ]]
echo "   Stale-revision guard caught HEAD $stale_head != pinned $cand_sha."

git -C "$review_wt" fetch -q origin impl/utc-export
git -C "$review_wt" checkout -q --detach "$cand_sha"
[[ "$(git -C "$review_wt" rev-parse HEAD)" == "$cand_sha" ]]
[[ -z "$(git -C "$review_wt" status --porcelain)" ]]

check_seeded_defect_log() {
    local rc=$1 log=$2
    [[ "$rc" -eq 1 ]] || return 1
    grep -qE '^Ran 1 test ' "$log" || return 1
    grep -qE '^FAILED \(failures=1\)$' "$log" || return 1
    grep -qE '^FAIL: test_utc_z_format ' "$log" || return 1
    grep -qF "AssertionError: '2026-12-13T17:00:00+02:00' != '2026-12-13T15:00:00Z'" "$log" || return 1
}

check_positive_pass_log() {
    local rc=$1 log=$2
    [[ "$rc" -eq 0 ]] || return 1
    grep -qE '^test_utc_z_format .* \.\.\. ok$' "$log" || return 1
    grep -qE '^Ran 1 test ' "$log" || return 1
    grep -q '^OK$' "$log" || return 1
}

expect_reject() {
    if "$@"; then
        echo "Adversarial control failed: $* unexpectedly accepted bad log" >&2
        return 1
    fi
}

# Adversarial negative controls for reviewer log validators (including single-fault
# logs where every other field is valid).
printf 'usage: bad arg\n' > "$demo/adv-exit2.log"
expect_reject check_seeded_defect_log 2 "$demo/adv-exit2.log"
printf 'Ran 0 tests in 0.000s\n\nOK\n' > "$demo/adv-zero.log"
expect_reject check_seeded_defect_log 1 "$demo/adv-zero.log"
expect_reject check_positive_pass_log 0 "$demo/adv-zero.log"
printf 'ERROR: test_utc_z_format\nImportError: boom\nRan 1 test in 0.000s\n\nFAILED (errors=1)\n' > "$demo/adv-err.log"
expect_reject check_seeded_defect_log 1 "$demo/adv-err.log"
printf 'Ran 1 test in 0.000s\n\nOK\n' > "$demo/adv-unnamed.log"
expect_reject check_positive_pass_log 0 "$demo/adv-unnamed.log"

cat > "$demo/adv-defect-valid.log" <<'LOG'
FAIL: test_utc_z_format (test_orchard_export.TestOrchardExport)
AssertionError: '2026-12-13T17:00:00+02:00' != '2026-12-13T15:00:00Z'
Ran 1 test in 0.000s

FAILED (failures=1)
LOG
expect_reject check_seeded_defect_log 2 "$demo/adv-defect-valid.log"

cat > "$demo/adv-defect-wrong-assert.log" <<'LOG'
FAIL: test_utc_z_format (test_orchard_export.TestOrchardExport)
AssertionError: '2026-12-13T15:00:00+00:00' != '2026-12-13T15:00:00Z'
Ran 1 test in 0.000s

FAILED (failures=1)
LOG
expect_reject check_seeded_defect_log 1 "$demo/adv-defect-wrong-assert.log"

cat > "$demo/adv-defect-zero.log" <<'LOG'
FAIL: test_utc_z_format (test_orchard_export.TestOrchardExport)
AssertionError: '2026-12-13T17:00:00+02:00' != '2026-12-13T15:00:00Z'
Ran 0 tests in 0.000s

FAILED (failures=1)
LOG
expect_reject check_seeded_defect_log 1 "$demo/adv-defect-zero.log"

cat > "$demo/adv-defect-failures2.log" <<'LOG'
FAIL: test_utc_z_format (test_orchard_export.TestOrchardExport)
AssertionError: '2026-12-13T17:00:00+02:00' != '2026-12-13T15:00:00Z'
Ran 1 test in 0.000s

FAILED (failures=2)
LOG
expect_reject check_seeded_defect_log 1 "$demo/adv-defect-failures2.log"

cat > "$demo/adv-defect-wrong-test.log" <<'LOG'
FAIL: test_other_format (test_orchard_export.TestOrchardExport)
AssertionError: '2026-12-13T17:00:00+02:00' != '2026-12-13T15:00:00Z'
Ran 1 test in 0.000s

FAILED (failures=1)
LOG
expect_reject check_seeded_defect_log 1 "$demo/adv-defect-wrong-test.log"

cat > "$demo/adv-pass-valid.log" <<'LOG'
test_utc_z_format (test_orchard_export.TestOrchardExport) ... ok
Ran 1 test in 0.000s

OK
LOG
expect_reject check_positive_pass_log 1 "$demo/adv-pass-valid.log"

cat > "$demo/adv-pass-zero.log" <<'LOG'
test_utc_z_format (test_orchard_export.TestOrchardExport) ... ok
Ran 0 tests in 0.000s

OK
LOG
expect_reject check_positive_pass_log 0 "$demo/adv-pass-zero.log"

cat > "$demo/adv-pass-wrong-test.log" <<'LOG'
test_other_format (test_orchard_export.TestOrchardExport) ... ok
Ran 1 test in 0.000s

OK
LOG
expect_reject check_positive_pass_log 0 "$demo/adv-pass-wrong-test.log"

cat > "$demo/adv-pass-no-ok.log" <<'LOG'
test_utc_z_format (test_orchard_export.TestOrchardExport) ... ok
Ran 1 test in 0.000s

FAILED (failures=1)
LOG
expect_reject check_positive_pass_log 0 "$demo/adv-pass-no-ok.log"

rc_r1=0
(cd "$review_wt" && python3 -B -m unittest discover -v -s . -p 'test_*.py') >"$demo/test-r1.log" 2>&1 || rc_r1=$?
check_seeded_defect_log "$rc_r1" "$demo/test-r1.log"

indep_rc=0
(cd "$review_wt" && python3 -B - <<'PY'
import sys
from datetime import datetime, timezone, timedelta
from orchard_export import format_export_ts

got = format_export_ts(datetime(2026, 7, 1, 12, 30, 0, tzinfo=timezone(timedelta(hours=-7))))
if got == "2026-07-01T19:30:00Z":
    sys.exit(0)
if "+02:00" in got:
    sys.exit(10)
sys.exit(11)
PY
) || indep_rc=$?
[[ "$indep_rc" -eq 10 ]]

# Adversarial control: unrelated ImportError exits 1, distinct from defect exit 10.
adv_indep_rc=0
(cd "$review_wt" && python3 -B -c 'import orchard_export_missing' >/dev/null 2>&1) || adv_indep_rc=$?
[[ "$adv_indep_rc" -ne 0 && "$adv_indep_rc" -ne 10 ]]
echo "   Seeded defect (+02:00 vs UTC Z) caught specifically (rc=1, 1 test, adversarial controls passed)."

del1=$(jq -er .data.delivery.delivery_id "$demo/claim-r1.json")
lease1=$(jq -er .data.delivery.lease_id "$demo/claim-r1.json")
comp1_req=$(uuid)
cat <<EOF > "$demo/result-r1.txt"
outcome: changes_required
commit: $cand_sha
command: python3 -B -m unittest discover -v -s . -p 'test_*.py'
finding: orchard_export.py emits +02:00 instead of UTC Z (test_utc_z_format + independent check failed).
EOF

comp1=$("$cli" complete --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$comp1_req" --lease "$lease1" --stdin --shareable "$del1" < "$demo/result-r1.txt")
comp1_retry=$("$cli" complete --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$comp1_req" --lease "$lease1" --stdin --shareable "$del1" < "$demo/result-r1.txt")
res1_id=$(jq -er .data.result.record_id <<<"$comp1")
res1_ver=$(jq -er .data.result.version <<<"$comp1")
[[ "$res1_id" == "$(jq -er .data.result.record_id <<<"$comp1_retry")" ]]

pub1_req=$(uuid)
pub1=$("$cli" publish --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$pub1_req" --to "agent/$impl_id" --kind response \
    --causation-id "$req1_event" --summary "Changes required for $cand_sha" \
    --version "$res1_ver" "$res1_id")
pub1_retry=$("$cli" publish --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$pub1_req" --to "agent/$impl_id" --kind response \
    --causation-id "$req1_event" --summary "Changes required for $cand_sha" \
    --version "$res1_ver" "$res1_id")
pub1_event=$(jq -er .data.event_id <<<"$pub1")
[[ "$pub1_event" == "$(jq -er .data.event_id <<<"$pub1_retry")" ]]

"$cli" event-status --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" "$pub1_event" | jq -e \
    --arg rev "agent/$rev_id" --arg impl "agent/$impl_id" --arg req "$req1_event" \
    --arg rid "$res1_id" --argjson ver "$res1_ver" '
    .data.event.from == $rev and .data.event.causation_id == $req and
    .data.event.ref.record_id == $rid and .data.event.ref.version == $ver and
    (.data.deliveries | length == 1) and .data.deliveries[0].consumer == $impl' >/dev/null

python3 -B - "$demo/cairn-claude.json" "$impl_id" "$impl_exec" "$rev_id" "$req1_event" "$pub1_event" "$res1_id" "$res1_ver" <<'PY'
import json, os, pathlib, select, subprocess, sys
cfg = json.loads(pathlib.Path(sys.argv[1]).read_text())["mcpServers"]["cairn"]
impl_id, impl_exec, rev_id, req1_event, pub1_event, res1_id, res1_ver = (
    sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5], sys.argv[6], sys.argv[7], int(sys.argv[8])
)
env = dict(os.environ, CAIRN_DATABASE_URL="host=/absent-mcp-client dbname=denied")
env.pop("HOME", None); env.pop("CAIRN_HOME", None)
proc = subprocess.Popen([cfg["command"], *cfg["args"]], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, env=env)
def rpc(rid, method, params):
    proc.stdin.write(json.dumps({"jsonrpc": "2.0", "id": rid, "method": method, "params": params}) + "\n")
    proc.stdin.flush()
    if not select.select([proc.stdout], [], [], 15)[0]:
        raise SystemExit(f"{method} timed out")
    return json.loads(proc.stdout.readline())["result"]
def call(rid, name, args):
    res = rpc(rid, "tools/call", {"name": name, "arguments": args})
    text = res["content"][0]["text"]
    if res.get("isError"):
        raise SystemExit(f"{name} failed: {text}")
    return json.loads(text)
try:
    rpc(1, "initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "msg-probe", "version": "1"}})
    proc.stdin.write(json.dumps({"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}) + "\n")
    proc.stdin.flush()
    ag_res = call(2, "cairn_agents", {"agent": impl_id})
    if ag_res["agents"][0]["agent_id"] != impl_id:
        raise SystemExit(f"Unexpected cairn_agents lookup: {ag_res}")
    req_ev = call(3, "cairn_event_status", {"event_id": req1_event, "agent_id": impl_id, "execution_id": impl_exec})
    d_req = req_ev["deliveries"][0]
    if d_req["state"] != "handled" or d_req["result"] != {"record_id": res1_id, "version": res1_ver}:
        raise SystemExit(f"Unexpected req1 cairn_event_status: {req_ev}")
    pub_ev = call(4, "cairn_event_status", {"event_id": pub1_event, "agent_id": impl_id, "execution_id": impl_exec})
    if pub_ev["from"] != f"agent/{rev_id}" or pub_ev["kind"] != "response" or len(pub_ev["deliveries"]) != 1 or pub_ev["deliveries"][0]["consumer"] != f"agent/{impl_id}":
        raise SystemExit(f"Unexpected pub1 cairn_event_status: {pub_ev}")
finally:
    proc.stdin.close(); proc.wait(timeout=5)
if proc.returncode != 0:
    raise SystemExit(proc.stderr.read())
PY
echo "   Round 1 response $pub1_event verified via CLI retry + stdio MCP (cairn_agents, cairn_event_status)."

"$cli" inbox next --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" > "$demo/reply-r1.json"
[[ "$(jq -er .data.delivery.event.causation_id "$demo/reply-r1.json")" == "$req1_event" ]]
[[ "$(jq -er .data.delivery.event.ref.record_id "$demo/reply-r1.json")" == "$res1_id" ]]
[[ "$(jq -er .data.delivery.event.ref.version "$demo/reply-r1.json")" == "$res1_ver" ]]
reply1_body=$(jq -ec '.data.delivery.event.ref' "$demo/reply-r1.json" | \
    "$cli" agent --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" history | \
    jq -er '.data.versions[0].body')
[[ "$reply1_body" == *"changes_required"* && "$reply1_body" == *"$cand_sha"* ]]
"$cli" ack --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" \
    --request-id "$(uuid)" --lease "$(jq -er .data.delivery.lease_id "$demo/reply-r1.json")" \
    "$(jq -er .data.delivery.delivery_id "$demo/reply-r1.json")" >/dev/null

echo "5. Round 2 (CLI): scripted implementer fixes defect; reviewer reads request, verifies fixed commit, and passes."
cat <<'PY' > "$impl_wt/orchard_export.py"
from datetime import datetime, timezone

def format_export_ts(dt: datetime) -> str:
    return dt.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
PY
rc_impl_r2=0
(cd "$impl_wt" && python3 -B -m unittest discover -v -s . -p 'test_*.py') >"$demo/impl-r2.log" 2>&1 || rc_impl_r2=$?
check_positive_pass_log "$rc_impl_r2" "$demo/impl-r2.log"
git -C "$impl_wt" add orchard_export.py
git -C "$impl_wt" commit -q -m "Format Orchard timestamps in UTC Z"
git -C "$impl_wt" push -q origin HEAD:refs/heads/impl/utc-export
fixed_sha=$(git -C "$impl_wt" rev-parse HEAD)

"$cli" agents resolve --profile practice --harness codex --project orchard \
    --workspace "$review_wt" | jq -e '.data | select(.state=="unique") | .resolution' > "$demo/res-r2.json"

cat <<EOF > "$demo/req-r2.txt"
Review pinned commit $fixed_sha in isolated worktree $review_wt.
Verify git rev-parse HEAD == $fixed_sha and clean git status --porcelain, then run:
python3 -B -m unittest discover -s . -p 'test_*.py'
EOF

req2_event=$("$cli" agent --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" \
    send --journal "$demo/journal-r2.json" --repo "$collection" --kind request \
    --stdin --shareable --resolution "$demo/res-r2.json" \
    --summary "Re-review Orchard commit $fixed_sha" < "$demo/req-r2.txt" | jq -er .data.event_id)

"$cli" inbox next --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" > "$demo/claim-r2.json"
req2_body=$(jq -ec '.data.delivery.event.ref' "$demo/claim-r2.json" | \
    "$cli" agent --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" history | \
    jq -er '.data.versions[0].body')
[[ "$req2_body" == *"$fixed_sha"* ]]

git -C "$review_wt" fetch -q origin impl/utc-export
git -C "$review_wt" checkout -q --detach "$fixed_sha"
[[ "$(git -C "$review_wt" rev-parse HEAD)" == "$fixed_sha" ]]
[[ -z "$(git -C "$review_wt" status --porcelain)" ]]
rc_r2=0
(cd "$review_wt" && python3 -B -m unittest discover -v -s . -p 'test_*.py') >"$demo/test-r2.log" 2>&1 || rc_r2=$?
check_positive_pass_log "$rc_r2" "$demo/test-r2.log"

indep_r2_rc=0
(cd "$review_wt" && python3 -B - <<'PY'
import sys
from datetime import datetime, timezone, timedelta
from orchard_export import format_export_ts

got = format_export_ts(datetime(2026, 7, 1, 12, 30, 0, tzinfo=timezone(timedelta(hours=-7))))
sys.exit(0 if got == "2026-07-01T19:30:00Z" else 10)
PY
) || indep_r2_rc=$?
[[ "$indep_r2_rc" -eq 0 ]]

del2=$(jq -er .data.delivery.delivery_id "$demo/claim-r2.json")
lease2=$(jq -er .data.delivery.lease_id "$demo/claim-r2.json")
comp2=$("$cli" complete --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$(uuid)" --lease "$lease2" --stdin --shareable "$del2" <<EOF
outcome: pass
commit: $fixed_sha
command: python3 -B -m unittest discover -s . -p 'test_*.py'
result: Ran 1 test (OK) plus independent UTC check passed.
EOF
)
res2_id=$(jq -er .data.result.record_id <<<"$comp2")
res2_ver=$(jq -er .data.result.version <<<"$comp2")

pub2_req=$(uuid)
pub2=$("$cli" publish --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$pub2_req" --to "agent/$impl_id" --kind response \
    --causation-id "$req2_event" --summary "Pass for $fixed_sha" \
    --version "$res2_ver" "$res2_id")
pub2_retry=$("$cli" publish --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$pub2_req" --to "agent/$impl_id" --kind response \
    --causation-id "$req2_event" --summary "Pass for $fixed_sha" \
    --version "$res2_ver" "$res2_id")
pub2_event=$(jq -er .data.event_id <<<"$pub2")
[[ "$pub2_event" == "$(jq -er .data.event_id <<<"$pub2_retry")" ]]

"$cli" event-status --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" "$pub2_event" | jq -e \
    --arg rev "agent/$rev_id" --arg impl "agent/$impl_id" --arg req "$req2_event" \
    --arg rid "$res2_id" --argjson ver "$res2_ver" '
    .data.event.from == $rev and .data.event.causation_id == $req and
    .data.event.ref.record_id == $rid and .data.event.ref.version == $ver and
    (.data.deliveries | length == 1) and .data.deliveries[0].consumer == $impl' >/dev/null

"$cli" inbox next --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" > "$demo/reply-r2.json"
[[ "$(jq -er .data.delivery.event.causation_id "$demo/reply-r2.json")" == "$req2_event" ]]
[[ "$(jq -er .data.delivery.event.ref.record_id "$demo/reply-r2.json")" == "$res2_id" ]]
[[ "$(jq -er .data.delivery.event.ref.version "$demo/reply-r2.json")" == "$res2_ver" ]]
reply2_body=$(jq -ec '.data.delivery.event.ref' "$demo/reply-r2.json" | \
    "$cli" agent --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" history | \
    jq -er '.data.versions[0].body')
[[ "$reply2_body" == *"pass"* && "$reply2_body" == *"$fixed_sha"* ]]
"$cli" ack --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" \
    --request-id "$(uuid)" --lease "$(jq -er .data.delivery.lease_id "$demo/reply-r2.json")" \
    "$(jq -er .data.delivery.delivery_id "$demo/reply-r2.json")" >/dev/null

"$cli" agents leave --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" >/dev/null
"$cli" agents leave --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" >/dev/null
echo "   Scripted reviewer CLI verified $fixed_sha cleanly; causal reply ref + body acknowledged."
echo "Recipe 2 scripted CLI + stdio checks passed (live model sessions not started); cleanup runs on exit."
