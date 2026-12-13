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

if [[ -n "${GIT_DIR:-}${GIT_WORK_TREE:-}${GIT_INDEX_FILE:-}${GIT_OBJECT_DIRECTORY:-}${GIT_ALTERNATE_OBJECT_DIRECTORIES:-}${GIT_COMMON_DIR:-}${GIT_CONFIG_PARAMETERS:-}${GIT_CONFIG_COUNT:-}${GIT_SSH_COMMAND:-}" ]]; then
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

echo "1. Prepare isolated Orchard fixture repo, local-only remote, and two external worktrees."
origin_repo="$demo/orchard-origin.git"
git init --bare -q "$origin_repo"
git clone -q "$origin_repo" "$seed_repo" 2>/dev/null
git -C "$seed_repo" config user.name "Orchard Practice"
git -C "$seed_repo" config user.email "practice@orchard.example"
printf '# Orchard disposable fixture\n' > "$seed_repo/README.md"
printf '__pycache__/\n*.pyc\n' > "$seed_repo/.gitignore"
git -C "$seed_repo" add README.md .gitignore
git -C "$seed_repo" commit -q -m "Initial Orchard fixture"
git -C "$seed_repo" push -q -u origin HEAD:main
base_sha=$(git -C "$seed_repo" rev-parse HEAD)
git -C "$seed_repo" worktree add -q -b impl/utc-export "$impl_wt" "$base_sha"
git -C "$seed_repo" worktree add -q --detach "$review_wt" "$base_sha"
git -C "$impl_wt" config user.name "Orchard Implementer"
git -C "$impl_wt" config user.email "impl@orchard.example"

for repo_dir in "$seed_repo" "$impl_wt" "$review_wt"; do
    [[ "$(git -C "$repo_dir" remote get-url origin)" == "$origin_repo" ]]
done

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
require(set(codex_cfg["enabled_tools"]) == (memory_tools | session_tools), repr(codex_cfg["enabled_tools"]))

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

if (cd "$review_wt" && python3 -B -m unittest discover -s . -p 'test_*.py') >"$demo/test-r1.log" 2>&1; then
    echo "Expected seeded defect to fail in Round 1" >&2
    exit 1
fi
grep -qE '^Ran 1 test ' "$demo/test-r1.log"
grep -qE '^FAILED \(failures=1\)$' "$demo/test-r1.log"
grep -q 'FAIL: test_utc_z_format' "$demo/test-r1.log"
grep -q '+02:00' "$demo/test-r1.log"

(cd "$review_wt" && python3 -B - <<'PY'
from datetime import datetime, timezone, timedelta
from orchard_export import format_export_ts

got = format_export_ts(datetime(2026, 7, 1, 12, 30, 0, tzinfo=timezone(timedelta(hours=-7))))
if got == "2026-07-01T19:30:00Z" or "+02:00" not in got:
    raise SystemExit(f"Expected independent check to catch +02:00 defect, got {got!r}")
PY
)
echo "   Seeded defect (+02:00 vs UTC Z) caught by unittest (1 test, 1 failure) and independent check."

del1=$(jq -er .data.delivery.delivery_id "$demo/claim-r1.json")
lease1=$(jq -er .data.delivery.lease_id "$demo/claim-r1.json")
comp1_req=$(uuid)
cat <<EOF > "$demo/result-r1.txt"
outcome: changes_required
commit: $cand_sha
command: python3 -B -m unittest discover -s . -p 'test_*.py'
finding: orchard_export.py emits +02:00 instead of UTC Z (test_utc_z_format + independent check failed).
EOF

comp1=$("$cli" complete --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$comp1_req" --lease "$lease1" --stdin --shareable "$del1" < "$demo/result-r1.txt")
comp1_retry=$("$cli" complete --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$comp1_req" --lease "$lease1" --stdin --shareable "$del1" < "$demo/result-r1.txt")
res1_id=$(jq -er .data.result.record_id <<<"$comp1")
res1_ver=$(jq -er .data.result.version <<<"$comp1")
[[ "$res1_id" == "$(jq -er .data.result.record_id <<<"$comp1_retry")" ]]

"$cli" publish --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$(uuid)" --to "agent/$impl_id" --kind response \
    --causation-id "$req1_event" --summary "Changes required for $cand_sha" \
    --version "$res1_ver" "$res1_id" >/dev/null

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
(cd "$impl_wt" && python3 -B -m unittest discover -s . -p 'test_*.py') >"$demo/impl-r2.log" 2>&1
grep -qE '^Ran 1 test ' "$demo/impl-r2.log" && grep -q '^OK$' "$demo/impl-r2.log"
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
(cd "$review_wt" && python3 -B -m unittest discover -s . -p 'test_*.py') >"$demo/test-r2.log" 2>&1
grep -qE '^Ran 1 test ' "$demo/test-r2.log" && grep -q '^OK$' "$demo/test-r2.log"

(cd "$review_wt" && python3 -B - <<'PY'
from datetime import datetime, timezone, timedelta
from orchard_export import format_export_ts

got = format_export_ts(datetime(2026, 7, 1, 12, 30, 0, tzinfo=timezone(timedelta(hours=-7))))
if got != "2026-07-01T19:30:00Z":
    raise SystemExit(f"Expected 2026-07-01T19:30:00Z, got {got!r}")
PY
)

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

"$cli" publish --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$(uuid)" --to "agent/$impl_id" --kind response \
    --causation-id "$req2_event" --summary "Pass for $fixed_sha" \
    --version "$res2_ver" "$res2_id" >/dev/null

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
