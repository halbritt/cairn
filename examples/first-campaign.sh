#!/usr/bin/env bash
# A real local API and database, with one script playing every session.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
cli="$PWD/bin/cairn"
[[ -x "$cli" ]] || { echo 'Run make build first.' >&2; exit 1; }
command -v jq >/dev/null || { echo 'Install jq first.' >&2; exit 1; }

unset CAIRN_DATABASE_URL
mkdir -p "$HOME/.cache"
demo=$(mktemp -d "$HOME/.cache/cairn-demo.XXXXXXXX")
export CAIRN_HOME="$demo"
api=
cleanup() {
    if [[ -n $api ]]; then
        kill "$api" 2>/dev/null || true
        wait "$api" || true
    fi
    if "$cli" store stop >/dev/null; then
        rm -rf -- "$demo"
    else
        echo "Check the demo store in $demo before removing it." >&2
        exit 1
    fi
}
trap cleanup EXIT
trap 'exit 1' INT TERM
"$cli" store init >/dev/null
"$cli" profile create --name demo --repo "$PWD" --destination hosted >/dev/null
"$cli" serve >"$demo/server.log" 2>&1 &
api=$!
agent() { "$cli" agent --profile demo "$@"; }
for ((i=0; i<100; i++)); do
    if agent version >/dev/null 2>&1; then break; fi
    kill -0 "$api" 2>/dev/null || break
    sleep 0.1
done
agent version >/dev/null || { cat "$demo/server.log" >&2; exit 1; }

echo '1. Save a decision and find it again.'
note=$(agent remember --repo "$PWD" --kind decision --shareable 'Orchard exports use UTC.')
agent search --repo "$PWD" --task orchard --run first-try 'Orchard exports' |
    jq -e '.data.index[0].pull_arguments' | agent pull |
    jq -er --argjson saved "$note" '.data.selection.record |
        select(.record_id==$saved.data.record_id and .version==$saved.data.version) | .body'

# Only this demo creates test identities. A connected client uses its own session.
uuid() { cat /proc/sys/kernel/random/uuid; }
declare -A sessions
for actor in chief a b c d; do
    registration=$("$cli" agents register --profile demo --repo "$PWD" \
        --request-id "$(uuid)" --binding "demo-$actor" --native-session "$(uuid)" \
        --harness generic --project orchard --workspace "$PWD" --state idle \
        --delivery-mode existing-session)
    id=$(jq -er .data.agent_id <<<"$registration")
    execution=$(jq -er .data.execution_id <<<"$registration")
    sessions["session:$id"]="$id:$execution"
    if [[ $actor == chief ]]; then chief=${sessions["session:$id"]}; fi
done
campaign() {
    local session=$1 action=$2
    shift 2
    "$cli" campaign "$action" --profile demo --repo "$PWD" --session "$session" "$@"
}
scope=(--project orchard --workspace "$PWD" --shareable)
echo '2. Preview four roles. The chief stays outside the team.'
preview=$(campaign "$chief" preview "${scope[@]}")
jq -r '.data.assignments[] | "   \(.role)  \(.candidate_id)"' <<<"$preview"
snapshot=$(jq -er '.data | select(.ready) | .snapshot_id' <<<"$preview")
assigned_session() {
    local candidate
    candidate=$(jq -er --arg role "$1" '.data.assignments[] | select(.role==$role) | .candidate_id' <<<"$preview")
    echo "${sessions[$candidate]}"
}
lead=$(assigned_session lead)
editor=$(assigned_session documentarian)
reviewer=$(assigned_session reviewer)

echo '3. Start with that roster and accept as the selected lead.'
request=$(uuid)
start=$(campaign "$chief" start "${scope[@]}" --campaign first-review \
    --description 'Which time zone should the export use?' \
    --expected-snapshot "$snapshot" --request-id "$request")
id=$(jq -er .data.start_id <<<"$start")
campaign "$lead" accept --start-id "$id" --request-id "$(uuid)" >/dev/null
campaign "$chief" status --start-id "$id" | jq -er '.data | select(.state=="ready") | .state'

echo '4. Give the documentarian a source for the campaign brief.'
editorial() {
    local session=$1
    agent --agent-id "${session%:*}" --execution-id "${session#*:}" "documentarian-$2"
}
jq -n --arg repo "$PWD" --arg request "$(uuid)" --argjson note "$note" '
    {repo:$repo, campaign:"first-review", request_id:$request,
     body:"The saved decision specifies UTC.", source:($note.data | {record_id,version})}' |
    editorial "$reviewer" propose >/dev/null
batch=$(jq -n --arg repo "$PWD" --arg request "$(uuid)" '
    {repo:$repo, campaign:"first-review", request_id:$request}' | editorial "$editor" claim)
# This fresh campaign has exactly one proposal. Cite its change ID in the brief.
brief=$(jq -e --arg request "$(uuid)" '
    .data as $batch | $batch.entries[] | select(.kind=="proposal") |
    {campaign:"first-review", request_id:$request, token:$batch.token,
     brief:{expected_version:0, headline:"Orchard export format",
            body:"Use UTC for export timestamps.", evidence:[.id]},
     dispositions:{(.id|tostring):"accepted"}}' <<<"$batch" | editorial "$editor" apply)
jq -n --arg repo "$PWD" '{repo:$repo, campaign:"first-review"}' |
    editorial "$lead" status | jq -er --argjson saved "$brief" '
    .data.brief | select(.record_id==$saved.data.brief.record_id and .version==$saved.data.brief.version) |
    "Documentarian brief v\(.version): \(.body)"'

echo '5. Return a scripted result and close the team.'
campaign "$lead" result --start-id "$id" --outcome completed --summary 'Scripted example' \
    --record-id "$(jq -er .data.brief.record_id <<<"$brief")" --version "$(jq -er .data.brief.version <<<"$brief")" \
    --request-id "$(uuid)" >/dev/null
campaign "$chief" result --start-id "$id" |
    jq -e --argjson saved "$brief" '.data.result |
        select(.outcome=="completed" and .result==$saved.data.brief) | .result' |
    agent --agent-id "${chief%:*}" --execution-id "${chief#*:}" history |
    jq -er '.data.versions[0].body | select(contains("Use UTC for export timestamps."))'
"$cli" team set-campaign --profile demo --repo "$PWD" --session "$lead" \
    --campaign first-review --inactive --request-id "$(uuid)" >/dev/null
"$cli" team get --profile demo --repo "$PWD" --session "$lead" --campaign first-review |
    jq -er '.data | select(.active==false) | "Team closed."'
