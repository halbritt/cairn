#!/bin/sh
# Launch Cairn's stdio MCP server for one Muse session.
#
# Each session gets a fresh task and run label, like the hosted wrappers for
# the other harnesses. The harness label is reported, never verified.
#
# With messaging on, the session's Cairn identity is Muse's own
# MUSE_SESSION_ID, passed as the native session. Without it the launcher
# serves the memory tools only: the server must never resolve "self" from a
# parent process, such as the Claude Code session that started Muse.
#
# One registrar keeps that identity. When the plugin's lifecycle hooks are
# configured (a hook selection at
# $HOME/.config/cairn/lifecycle/muse/hook-selection.json), the hooks register
# the session and keep its inbox, and the launcher never registers it, even
# with CAIRN_REGISTER=1 in the environment. Without hooks the launcher
# registers MUSE_SESSION_ID, heartbeats while the MCP server runs, and leaves
# when the server exits. Registration is best effort: on failure the memory
# tools still start and only the self-scoped messaging tools stay
# unavailable.
#
# Environment overrides: CAIRN_BIN, CAIRN_SOCKET, CAIRN_TOKEN_FILE,
# CAIRN_REPO, CAIRN_MESSAGING=0 for memory tools only, CAIRN_REGISTER=0 to
# skip the launcher's registration, and CAIRN_BINDING for its binding name.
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

# The MCP server falls back to CLAUDE_CODE_SESSION_ID for its conversation.
# A Muse started from a Claude Code session can inherit that variable, and it
# names the parent, never this Muse session.
unset CLAUDE_CODE_SESSION_ID

set -- "$cairn_bin" mcp \
  --socket "$socket" \
  --token-file "$token_file" \
  --repo "$repo" \
  --task "muse/$session_id" --run "$session_id" \
  --client-harness muse \
  --search-view compact/1 --tool-profile compact/2

if [ "${CAIRN_MESSAGING:-1}" != "0" ] && [ -z "${MUSE_SESSION_ID:-}" ]; then
  printf '%s\n' "cairn-muse: MUSE_SESSION_ID is unset; serving memory tools only" >&2
elif [ "${CAIRN_MESSAGING:-1}" != "0" ]; then
  set -- "$@" --messaging --native-session "$MUSE_SESSION_ID"
  register=${CAIRN_REGISTER:-1}
  if [ -f "$HOME/.config/cairn/lifecycle/muse/hook-selection.json" ]; then
    register=0
  fi
  if [ "$register" != "0" ]; then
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

exec "$@"
