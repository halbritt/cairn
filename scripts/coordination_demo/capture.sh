#!/usr/bin/env bash
# Capture the coordination demo's outcomes from a real Cairn CLI run.
#
# Builds the CLI from this checkout, starts a disposable store under
# $HOME/.cache, and runs two SCRIPTED roles (no live agents, no inference):
# an implementer sends a review request for a synthetic Orchard commit with a
# seeded time-zone defect; a reviewer claims it, computes the expected UTC
# value independently, catches the failure, completes the request and replies;
# the implementer receives exactly one reply caused by the request.
#
# Every fact written to OUTCOMES is asserted first. The file holds no
# operational IDs, paths, prompts or personal data: only role labels, the CLI
# source revision, synthetic fixture values, counts and booleans.
#
# Usage: scripts/coordination_demo/capture.sh OUTCOMES.json
# Run it through: mise run host:exec --timeout 6m --weight 1 -- scripts/coordination_demo/capture.sh OUT
set -euo pipefail
umask 077
[[ $# -eq 1 ]] || { echo 'usage: capture.sh OUTCOMES.json' >&2; exit 2; }
out=$1
cd "$(dirname "$0")/../.."
repo=$PWD
for tool in go git jq python3; do
    command -v "$tool" >/dev/null || { echo "Install $tool first." >&2; exit 1; }
done

# The CLI source must be exactly the recorded revision: only this demo's own
# paths may differ from HEAD.
revision=$(git -C "$repo" rev-parse HEAD)
if [[ -n "$(git -C "$repo" status --porcelain -- . ':!scripts/coordination_demo' ':!docs/images/coordination-demo')" ]]; then
    echo 'Refusing: CLI source differs from HEAD; commit or discard first.' >&2
    exit 1
fi

unset CAIRN_DATABASE_URL CAIRN_SESSION_ID CAIRN_CALLER_DIAGNOSTICS PYTHONOPTIMIZE
for name in GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_COMMON_DIR GIT_CONFIG GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT; do
    [[ -z "${!name:-}" ]] || { echo "Refusing inherited $name." >&2; exit 1; }
done

mkdir -p "$HOME/.cache"
demo=$(mktemp -d "$HOME/.cache/cairn-coordination-demo.XXXXXXXX")
cli="$demo/cairn"
export CAIRN_HOME="$demo/cairn-home"
mkdir -p "$CAIRN_HOME"
api=
impl_id= impl_exec= rev_id= rev_exec=
cleanup() {
    if [[ -n $api ]] && kill -0 "$api" 2>/dev/null; then
        [[ -z $impl_id ]] || "$cli" agents leave --profile demo --agent-id "$impl_id" --execution-id "$impl_exec" >/dev/null 2>&1 || true
        [[ -z $rev_id ]] || "$cli" agents leave --profile demo --agent-id "$rev_id" --execution-id "$rev_exec" >/dev/null 2>&1 || true
        kill "$api" 2>/dev/null || true
        wait "$api" 2>/dev/null || true
    fi
    if [[ -x $cli ]] && ! "$cli" store stop >/dev/null 2>&1; then
        echo "Check the demo store in $demo before removing it." >&2
        exit 1
    fi
    [[ "$demo" == "$HOME/.cache/cairn-coordination-demo."* ]] && rm -rf -- "$demo"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

(cd "$repo" && go build -o "$cli" ./cmd/cairn)

collection="demo:orchard"
"$cli" store init >/dev/null
"$cli" profile create --name demo --repo "$collection" --destination hosted >/dev/null
"$cli" serve >"$demo/server.log" 2>&1 &
api=$!
for ((i=0; i<100; i++)); do
    "$cli" agent --profile demo version >/dev/null 2>&1 && break
    kill -0 "$api" 2>/dev/null || break
    sleep 0.1
done
"$cli" agent --profile demo version >/dev/null || { cat "$demo/server.log" >&2; exit 1; }

# Synthetic fixture with fixed identity and dates, so commit IDs are the same
# on every run.
cat <<EOF > "$demo/gitconfig"
[user]
	name = Orchard Demo
	email = demo@orchard.example
[core]
	hooksPath = $demo/no-hooks
[init]
	defaultBranch = main
[commit]
	gpgsign = false
EOF
export GIT_CONFIG_GLOBAL="$demo/gitconfig" GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_DATE='2026-12-13T10:00:00Z' GIT_COMMITTER_DATE='2026-12-13T10:00:00Z'
origin="$demo/orchard.git"
impl_wt="$demo/implementer"
review_wt="$demo/reviewer"
git init -q --bare "$origin"
git clone -q "$origin" "$impl_wt" 2>/dev/null
printf '# Orchard (synthetic demo fixture)\n' > "$impl_wt/README.md"
git -C "$impl_wt" add README.md
git -C "$impl_wt" commit -q -m "Orchard fixture"
cat <<'PY' > "$impl_wt/orchard_export.py"
from datetime import datetime, timedelta, timezone


def format_export_ts(dt: datetime) -> str:
    # Seeded defect: converts to +02:00 instead of UTC.
    return dt.astimezone(timezone(timedelta(hours=2))).isoformat()
PY
git -C "$impl_wt" add orchard_export.py
git -C "$impl_wt" commit -q -m "Format Orchard export timestamps"
git -C "$impl_wt" push -q origin HEAD:refs/heads/main
candidate=$(git -C "$impl_wt" rev-parse HEAD)
short=${candidate:0:7}
git clone -q "$origin" "$review_wt" 2>/dev/null

uuid() { cat /proc/sys/kernel/random/uuid; }
register() {
    "$cli" agents register --profile demo --repo "$collection" \
        --request-id "$(uuid)" --binding "$1" --native-session "$(uuid)" \
        --harness other --project orchard --workspace "$2" \
        --task "$3" --state idle --delivery-mode existing-session
}
reg=$(register demo-implementer "$impl_wt" "Scripted implementer")
impl_id=$(jq -er .data.agent_id <<<"$reg"); impl_exec=$(jq -er .data.execution_id <<<"$reg")
reg=$(register demo-reviewer "$review_wt" "Scripted reviewer")
rev_id=$(jq -er .data.agent_id <<<"$reg"); rev_exec=$(jq -er .data.execution_id <<<"$reg")
as_impl=(--profile demo --agent-id "$impl_id" --execution-id "$impl_exec")
as_rev=(--profile demo --agent-id "$rev_id" --execution-id "$rev_exec")

# 1. Implementer sends the request; a retry with the same journal must return
# the same event and leave one delivery.
"$cli" agents resolve --profile demo --harness other --project orchard --workspace "$review_wt" |
    jq -e '.data | select(.state=="unique") | .resolution' > "$demo/resolution.json"
request_summary="Review Orchard commit $short"
printf 'Review pinned commit %s. Check UTC export.\n' "$candidate" > "$demo/request.txt"
send() {
    "$cli" agent "${as_impl[@]}" send --journal "$demo/journal.json" --repo "$collection" \
        --kind request --stdin --shareable --resolution "$demo/resolution.json" \
        --summary "$request_summary" < "$demo/request.txt" | jq -er .data.event_id
}
request_event=$(send)
[[ "$(send)" == "$request_event" ]]
retry_same_event=true
request_deliveries=$("$cli" event-status "${as_impl[@]}" "$request_event" | jq -er '.data.deliveries | length')
[[ $request_deliveries == 1 ]]

# 2. Reviewer claims it and reads the exact request.
"$cli" inbox next "${as_rev[@]}" > "$demo/claim.json"
[[ "$(jq -er .data.delivery.event.event_id "$demo/claim.json")" == "$request_event" ]]
[[ "$(jq -er .data.delivery.event.summary "$demo/claim.json")" == "$request_summary" ]]
body=$(jq -ec .data.delivery.event.ref "$demo/claim.json" | "$cli" agent "${as_rev[@]}" history | jq -er '.data.versions[0].body')
[[ $body == *"$candidate"* ]]
claimed_commit=$short

# 3. Reviewer checks out the pinned commit and computes the expected value on
# its own, without the implementer's code.
git -C "$review_wt" fetch -q origin main
git -C "$review_wt" checkout -q --detach "$candidate"
[[ "$(git -C "$review_wt" rev-parse HEAD)" == "$candidate" && -z "$(git -C "$review_wt" status --porcelain)" ]]
check=$(cd "$review_wt" && python3 -I -B - <<'PY'
import json, sys
from datetime import datetime, timedelta, timezone
sys.path.insert(0, ".")
from orchard_export import format_export_ts
moment = datetime(2026, 7, 1, 12, 30, tzinfo=timezone(timedelta(hours=-7)))
want = moment.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
got = format_export_ts(moment)
print(json.dumps({"input": "2026-07-01 12:30 -07:00", "want": want, "got": got, "passed": got == want}))
PY
)
[[ "$(jq -r .want <<<"$check")" == "2026-07-01T19:30:00Z" ]]
[[ "$(jq -r .got <<<"$check")" == "2026-07-01T21:30:00+02:00" ]]
[[ "$(jq -r .passed <<<"$check")" == false ]]

# 4. Reviewer completes the request and publishes the reply, caused by it.
outcome=changes_required
printf 'outcome: %s\ncommit: %s\nfinding: export uses +02:00, not UTC Z.\n' "$outcome" "$candidate" > "$demo/result.txt"
complete=$("$cli" complete "${as_rev[@]}" --request-id "$(uuid)" \
    --lease "$(jq -er .data.delivery.lease_id "$demo/claim.json")" --stdin --shareable \
    "$(jq -er .data.delivery.delivery_id "$demo/claim.json")" < "$demo/result.txt")
result_id=$(jq -er .data.result.record_id <<<"$complete"); result_version=$(jq -er .data.result.version <<<"$complete")
response_event=$("$cli" publish "${as_rev[@]}" --request-id "$(uuid)" --to "agent/$impl_id" --kind response \
    --causation-id "$request_event" --summary "Changes required for $short" \
    --version "$result_version" "$result_id" | jq -er .data.event_id)
"$cli" event-status "${as_rev[@]}" "$response_event" | jq -e --arg req "$request_event" --arg impl "agent/$impl_id" \
    '.data.event.causation_id == $req and (.data.deliveries | length == 1) and .data.deliveries[0].consumer == $impl' >/dev/null
response_deliveries=1
"$cli" event-status "${as_impl[@]}" "$request_event" | jq -e --arg rid "$result_id" --argjson ver "$result_version" \
    '.data.deliveries[0].state == "handled" and .data.deliveries[0].result == {record_id: $rid, version: $ver}' >/dev/null
request_handled=true

# 5. Implementer receives the reply: caused by its request, carrying the
# reviewer's outcome. After acknowledging it, the inbox is empty: one reply.
"$cli" inbox next "${as_impl[@]}" > "$demo/reply.json"
[[ "$(jq -er .data.delivery.event.event_id "$demo/reply.json")" == "$response_event" ]]
[[ "$(jq -er .data.delivery.event.causation_id "$demo/reply.json")" == "$request_event" ]]
reply_body=$(jq -ec .data.delivery.event.ref "$demo/reply.json" | "$cli" agent "${as_impl[@]}" history | jq -er '.data.versions[0].body')
[[ $reply_body == "outcome: $outcome"* ]]
"$cli" ack "${as_impl[@]}" --request-id "$(uuid)" --lease "$(jq -er .data.delivery.lease_id "$demo/reply.json")" \
    "$(jq -er .data.delivery.delivery_id "$demo/reply.json")" >/dev/null
"$cli" inbox next "${as_impl[@]}" > "$demo/after.json"
jq -e '.data.delivery == null' "$demo/after.json" >/dev/null
replies_received=1

jq -n --arg revision "$revision" --arg commit "$short" --arg summary "$request_summary" \
    --argjson check "$check" --arg outcome "$outcome" \
    --argjson request_deliveries "$request_deliveries" --argjson response_deliveries "$response_deliveries" \
    --argjson replies "$replies_received" --argjson retry "$retry_same_event" --argjson handled "$request_handled" \
    --arg claimed "$claimed_commit" '{
    schema: "cairn.coordination-demo/1",
    source_revision: $revision,
    roles: {implementer: "scripted", reviewer: "scripted"},
    fixture: {synthetic: true, candidate_commit: $commit},
    request: {summary: $summary, deliveries: $request_deliveries, retry_same_event: $retry},
    claim: {commit: $claimed},
    check: $check,
    reply: {outcome: $outcome, caused_by_request: true, request_handled: $handled,
            deliveries: $response_deliveries, received: $replies, acknowledged: true}
}' > "$out.tmp"
mv "$out.tmp" "$out"
echo "Captured verified outcomes for $short at ${revision:0:8}."
