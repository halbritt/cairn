#!/bin/sh
# Launch Cairn's stdio MCP server for one Muse session.
#
# Each session gets a fresh task and run label, like the hosted wrappers for
# the other harnesses. The harness label is reported, never verified.
#
# With messaging on, the launcher also gives the session a Cairn identity:
# it registers MUSE_SESSION_ID as the native session, heartbeats while the
# MCP server runs, and leaves when the server exits, so the session inbox
# tools resolve this conversation without any lifecycle hooks. Registration
# is best effort: on failure the memory tools still start and only the
# self-scoped messaging tools stay unavailable.
#
# Environment overrides: CAIRN_BIN, CAIRN_SOCKET, CAIRN_TOKEN_FILE,
# CAIRN_REPO, CAIRN_MESSAGING=0 for memory tools only, CAIRN_REGISTER=0 to
# skip registration, and CAIRN_BINDING for the registration binding name.
set -eu

cairn_bin=${CAIRN_BIN:-cairn}
socket=${CAIRN_SOCKET:-"$HOME/.local/share/cairn/api.sock"}
token_file=${CAIRN_TOKEN_FILE:-"$HOME/.local/share/cairn/hosted-agent.token"}
repo=${CAIRN_REPO:-"$HOME/git/cairn"}

new_uuid() {
  if [ -r /proc/sys/kernel/random/uuid ]; then
    read -r uuid < /proc/sys/kernel/random/uuid
    printf '%s' "$uuid"
  else
    printf '%s-%s' "$(date +%s)" "$$"
  fi
}

session_id=$(new_uuid)

set -- "$cairn_bin" mcp \
  --socket "$socket" \
  --token-file "$token_file" \
  --repo "$repo" \
  --task "muse/$session_id" --run "$session_id" \
  --client-harness muse \
  --search-view compact/1 --tool-profile compact/2

if [ "${CAIRN_MESSAGING:-1}" != "0" ]; then
  set -- "$@" --messaging
  if [ -n "${MUSE_SESSION_ID:-}" ]; then
    set -- "$@" --native-session "$MUSE_SESSION_ID"
    if [ "${CAIRN_REGISTER:-1}" != "0" ]; then
      workspace=$(pwd)
      project=${workspace##*/}
      [ -n "$project" ] || project=muse
      registered=$("$cairn_bin" agents register \
        --socket "$socket" --token-file "$token_file" --repo "$repo" \
        --request-id "$(new_uuid)" \
        --binding "${CAIRN_BINDING:-muse-plugin}" \
        --native-session "$MUSE_SESSION_ID" \
        --harness muse --project "$project" --workspace "$workspace" \
        2>/dev/null) || registered=""
      agent_id=$(printf '%s' "$registered" | sed -n 's/.*"agent_id":"\([^"]*\)".*/\1/p' | head -n 1)
      execution_id=$(printf '%s' "$registered" | sed -n 's/.*"execution_id":"\([^"]*\)".*/\1/p' | head -n 1)
      if [ -n "$agent_id" ] && [ -n "$execution_id" ]; then
        # Daemonize the heartbeat (own session, reparented to init) so a
        # harness teardown that kills the server's process tree cannot
        # kill it before it notices the death and leaves. The server is
        # this script's own PID once exec replaces the shell. If the
        # heartbeat still dies with the harness, Cairn presence expires
        # the session on its own within about 90 seconds.
        (CAIRN_HB_BIN="$cairn_bin" CAIRN_HB_SOCKET="$socket" \
        CAIRN_HB_TOKEN="$token_file" CAIRN_HB_AGENT="$agent_id" \
        CAIRN_HB_EXECUTION="$execution_id" CAIRN_HB_SERVER="$$" \
        setsid sh -c '
          while kill -0 "$CAIRN_HB_SERVER" 2>/dev/null; do
            "$CAIRN_HB_BIN" agents heartbeat \
              --socket "$CAIRN_HB_SOCKET" --token-file "$CAIRN_HB_TOKEN" \
              --agent-id "$CAIRN_HB_AGENT" --execution-id "$CAIRN_HB_EXECUTION" \
              >/dev/null 2>&1 || :
            sleep 25
          done
          "$CAIRN_HB_BIN" agents leave \
            --socket "$CAIRN_HB_SOCKET" --token-file "$CAIRN_HB_TOKEN" \
            --agent-id "$CAIRN_HB_AGENT" --execution-id "$CAIRN_HB_EXECUTION" \
            >/dev/null 2>&1 || :
        ' </dev/null >/dev/null 2>&1 &)
      else
        printf '%s\n' "cairn-muse: session registration failed; messaging identity unavailable" >&2
      fi
    fi
  fi
fi

exec "$@"
