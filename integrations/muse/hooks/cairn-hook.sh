#!/bin/sh
# Run Cairn's shared lifecycle hook for one Muse event.
#
# Muse gives hooks only HOME, PATH, TERM and its own plugin variables, so the
# hook finds cairn-lifecycle on PATH (or at $HOME/.local/bin, where install.sh
# puts it) and the installer's hook selection at
# $HOME/.config/cairn/lifecycle/muse/hook-selection.json. Without that
# selection the hook does nothing. It never fails the turn on its own:
# a missing program or any error prints an empty reply and exits 0.
event=${1:-}
lifecycle=$(command -v cairn-lifecycle 2>/dev/null) || lifecycle="$HOME/.local/bin/cairn-lifecycle"
if [ -z "$event" ] || [ ! -x "$lifecycle" ]; then
  cat >/dev/null 2>&1
  printf '{}\n'
  exit 0
fi
"$lifecycle" hook --harness muse --event "$event"
# Status 2 is a deliberate required-context refusal; anything else is open.
[ "$?" -eq 2 ] && exit 2
exit 0
