#!/bin/sh
# Launch Cairn's stdio MCP server for one Muse session.
#
# Each session gets a fresh task and run label, like the hosted wrappers for
# the other harnesses. The harness label is reported, never verified.
# Environment overrides: CAIRN_BIN, CAIRN_SOCKET, CAIRN_TOKEN_FILE,
# CAIRN_REPO, and CAIRN_MESSAGING=0 for memory tools only.
set -eu

cairn_bin=${CAIRN_BIN:-cairn}
socket=${CAIRN_SOCKET:-"$HOME/.local/share/cairn/api.sock"}
token_file=${CAIRN_TOKEN_FILE:-"$HOME/.local/share/cairn/hosted-agent.token"}
repo=${CAIRN_REPO:-"$HOME/git/cairn"}

if [ -r /proc/sys/kernel/random/uuid ]; then
  read -r session_id < /proc/sys/kernel/random/uuid
else
  session_id="$(date +%s)-$$"
fi

set -- "$cairn_bin" mcp \
  --socket "$socket" \
  --token-file "$token_file" \
  --repo "$repo" \
  --task "muse/$session_id" --run "$session_id" \
  --client-harness muse \
  --search-view compact/1 --tool-profile compact/2

if [ "${CAIRN_MESSAGING:-1}" != "0" ]; then
  set -- "$@" --messaging
fi

exec "$@"
