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
candidate=$(jq -er '.data.assignments[] | select(.role=="lead") | .candidate_id' <<<"$preview")
lead=${sessions[$candidate]}

echo '3. Start with that roster and accept as the selected lead.'
request=$(uuid)
start=$(campaign "$chief" start "${scope[@]}" --campaign first-review \
    --description 'Which time zone should the export use?' \
    --expected-snapshot "$snapshot" --request-id "$request")
id=$(jq -er .data.start_id <<<"$start")
campaign "$lead" accept --start-id "$id" --request-id "$(uuid)" >/dev/null
campaign "$chief" status --start-id "$id" | jq -er '.data | select(.state=="ready") | .state'

echo '4. Return a scripted result and close the team.'
answer=$(agent remember --repo "$PWD" --kind note --shareable 'Example answer: use UTC.')
campaign "$lead" result --start-id "$id" --outcome completed --summary 'Scripted example' \
    --record-id "$(jq -er .data.record_id <<<"$answer")" --version "$(jq -er .data.version <<<"$answer")" \
    --request-id "$(uuid)" >/dev/null
campaign "$chief" result --start-id "$id" |
    jq -e '.data.result | select(.outcome=="completed") | .result' | agent history |
    jq -er --argjson saved "$answer" '.data.versions[0] | select(.body==$saved.data.body) | .body'
"$cli" team set-campaign --profile demo --repo "$PWD" --session "$lead" \
    --campaign first-review --inactive --request-id "$(uuid)" >/dev/null
"$cli" team get --profile demo --repo "$PWD" --session "$lead" --campaign first-review |
    jq -er '.data | select(.active==false) | "Team closed."'
