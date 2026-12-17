#!/bin/sh
# Muse needs a distinct source file for each hook; every event runs the
# shared cairn-hook.sh.
exec sh "$(dirname "$0")/cairn-hook.sh" UserPromptSubmit
