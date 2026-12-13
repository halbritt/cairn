#!/usr/bin/env bash
# Exercise Recipe 2 (Claude Code implementer -> independent Codex reviewer at pinned
# commits in externally prepared worktrees, with stale-commit & seeded-defect catches)
# on a disposable local PostgreSQL cluster and Cairn API without starting model sessions.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
cli="$PWD/bin/cairn"
[[ -x "$cli" ]] || { echo 'Run make build first.' >&2; exit 1; }
for tool in jq git python3; do
    command -v "$tool" >/dev/null || { echo "Install $tool first." >&2; exit 1; }
done

unset CAIRN_DATABASE_URL
mkdir -p "$HOME/.cache"
demo=$(mktemp -d "$HOME/.cache/cairn-recipe2.XXXXXXXX")
export CAIRN_HOME="$demo/cairn-home"
mkdir -p "$CAIRN_HOME"
api=
seed_repo="$demo/orchard-seed"
impl_wt="$demo/orchard-impl"
review_wt="$demo/orchard-review"
cleanup() {
    if [[ -n $api ]]; then
        kill "$api" 2>/dev/null || true
        wait "$api" || true
    fi
    for wt in "$impl_wt" "$review_wt"; do
        if [[ -d "$wt" && -d "$seed_repo/.git" ]]; then
            git -C "$seed_repo" worktree remove --force "$wt" >/dev/null 2>&1 || true
        fi
    done
    if "$cli" store stop >/dev/null 2>&1; then
        rm -rf -- "$demo"
    else
        echo "Check the demo store in $demo before removing it." >&2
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

echo "1. Prepare isolated Orchard fixture repo and two external worktrees."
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

echo "2. Generate --messaging configs and register separate disposable sessions."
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

python3 - "$demo/cairn-claude.json" "$demo/codex-cairn.toml" <<'PY'
import json, pathlib, sys, tomllib
claude_cfg = json.loads(pathlib.Path(sys.argv[1]).read_text())["mcpServers"]["cairn"]
assert "--messaging" in claude_cfg["args"], claude_cfg
codex_cfg = tomllib.loads(pathlib.Path(sys.argv[2]).read_text())["mcp_servers"]["cairn"]
assert "--messaging" in codex_cfg["args"], codex_cfg
for tool in ("cairn_agents", "cairn_send", "cairn_inbox", "cairn_ack", "cairn_complete", "cairn_renew", "cairn_event_status"):
    assert tool in codex_cfg["enabled_tools"], (tool, codex_cfg["enabled_tools"])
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

echo "3. Round 1: implementer commits seeded defect and dispatches pinned-SHA request."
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
python3 -m unittest discover -s . -p 'test_*.py'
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
echo "   Round 1 request $req1_event dispatched (idempotent retry kept 1 delivery)."

echo "4. Reviewer Round 1: catch stale commit first, then catch seeded defect at $cand_sha."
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
echo "   Seeded defect caught at $cand_sha:"
tail -n 3 "$demo/test-r1.log" | sed 's/^/     /'

del1=$(jq -er .data.delivery.delivery_id "$demo/claim-r1.json")
lease1=$(jq -er .data.delivery.lease_id "$demo/claim-r1.json")
comp1_req=$(uuid)
cat <<EOF > "$demo/result-r1.txt"
outcome: changes_required
commit: $cand_sha
command: python3 -m unittest discover -s . -p 'test_*.py'
finding: orchard_export.py emits +02:00 instead of UTC Z (ExportTest.test_utc_z_format failed).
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
"$cli" ack --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" \
    --request-id "$(uuid)" --lease "$(jq -er .data.delivery.lease_id "$demo/reply-r1.json")" \
    "$(jq -er .data.delivery.delivery_id "$demo/reply-r1.json")" >/dev/null

echo "5. Round 2: implementer fixes defect, reviewer verifies fixed commit and passes."
cat <<'PY' > "$impl_wt/orchard_export.py"
from datetime import datetime, timezone

def format_export_ts(dt: datetime) -> str:
    return dt.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
PY
(cd "$impl_wt" && python3 -B -m unittest discover -s . -p 'test_*.py') >/dev/null 2>&1
git -C "$impl_wt" add orchard_export.py
git -C "$impl_wt" commit -q -m "Format Orchard timestamps in UTC Z"
git -C "$impl_wt" push -q origin HEAD:refs/heads/impl/utc-export
fixed_sha=$(git -C "$impl_wt" rev-parse HEAD)

"$cli" agents resolve --profile practice --harness codex --project orchard \
    --workspace "$review_wt" | jq -e '.data | select(.state=="unique") | .resolution' > "$demo/res-r2.json"

cat <<EOF > "$demo/req-r2.txt"
Review pinned commit $fixed_sha in isolated worktree $review_wt.
Verify git rev-parse HEAD == $fixed_sha and clean git status --porcelain, then run:
python3 -m unittest discover -s . -p 'test_*.py'
EOF

req2_event=$("$cli" agent --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" \
    send --journal "$demo/journal-r2.json" --repo "$collection" --kind request \
    --stdin --shareable --resolution "$demo/res-r2.json" \
    --summary "Re-review Orchard commit $fixed_sha" < "$demo/req-r2.txt" | jq -er .data.event_id)

"$cli" inbox next --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" > "$demo/claim-r2.json"
git -C "$review_wt" fetch -q origin impl/utc-export
git -C "$review_wt" checkout -q --detach "$fixed_sha"
[[ "$(git -C "$review_wt" rev-parse HEAD)" == "$fixed_sha" ]]
[[ -z "$(git -C "$review_wt" status --porcelain)" ]]
(cd "$review_wt" && python3 -B -m unittest discover -s . -p 'test_*.py') >"$demo/test-r2.log" 2>&1

del2=$(jq -er .data.delivery.delivery_id "$demo/claim-r2.json")
lease2=$(jq -er .data.delivery.lease_id "$demo/claim-r2.json")
comp2=$("$cli" complete --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" \
    --request-id "$(uuid)" --lease "$lease2" --stdin --shareable "$del2" <<EOF
outcome: pass
commit: $fixed_sha
command: python3 -m unittest discover -s . -p 'test_*.py'
result: Ran 1 test (OK).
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
"$cli" ack --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" \
    --request-id "$(uuid)" --lease "$(jq -er .data.delivery.lease_id "$demo/reply-r2.json")" \
    "$(jq -er .data.delivery.delivery_id "$demo/reply-r2.json")" >/dev/null

"$cli" agents leave --profile practice --agent-id "$impl_id" --execution-id "$impl_exec" >/dev/null
"$cli" agents leave --profile practice --agent-id "$rev_id" --execution-id "$rev_exec" >/dev/null
echo "   Reviewer verified $fixed_sha cleanly; causal reply acknowledged."
echo "Recipe 2 local checks passed; store and worktrees will be removed on exit."
