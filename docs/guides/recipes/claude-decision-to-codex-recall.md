# Recipe: Claude Code decision to fresh Codex recall

Save a shareable decision in Claude Code and retrieve its exact `record_id`,
`version`, and full body in a fresh Codex session, including recovery from a
wrong-collection failure.

- **Runnable local script:** [01-decision-recall.sh](../../../examples/recipes/01-decision-recall.sh)
- **Manual store setup:** [quickstart](../../quickstart.md)
- **Scope of scripted proof:** The runnable script drives config generation
  and `cairn mcp` over stdio JSON-RPC on disposable state. End-to-end live runs
  with real Claude Code and Codex model sessions remain pending.

## Duties and grants

| Actor | Duties | Grants and boundaries |
| --- | --- | --- |
| User | Start the disposable store and API, carry paths across clean shells, launch isolated fresh sessions, check IDs/versions, and run cleanup. | Owns `$CAIRN_HOME` and isolated practice configs. Never mixes practice tokens with operational stores or live `$HOME/.claude` / `$HOME/.codex`. |
| Claude Code (writer) | Verify connection (`cairn_client_info`) and save one unpredictable shareable Orchard decision via `cairn_remember`. | Uses an ordinary `hosted` profile created for `$COLLECTION` (without `--campaign-launcher`), and `cairn mcp` with `--tool-profile compact/2` (10 ordinary memory tools; no `--messaging` or `--documentarian`). |
| Codex (fresh reader) | Start with no prior thread history or answer files, search (`cairn_search`), and pull the whole note (`cairn_pull`). | Same `hosted` collection access (`$COLLECTION`). Cannot read `shareable: false` notes or records in other collections. |
| Cairn (`serve`, `mcp`, PostgreSQL) | Enforce profile collection/destination access, persist immutable versions, issue bounded receipts, and check idempotency. | Never starts client sessions, never copies notes across collections, and never certifies claim truth. |

## 1. Manual practice setup

From a clean Cairn checkout after `make build` (using Go 1.25+, `jq`, PostgreSQL
16+ with `pgvector`, and Python 3.11+ with `tomllib` for the automated script),
start a disposable store and API in Terminal 1:

```sh
if umask 077 &&
   export PATH="$PWD/bin:$PATH" &&
   mkdir -p "$HOME/.cache" &&
   unset CAIRN_DATABASE_URL &&
   CAIRN_HOME="$(mktemp -d "$HOME/.cache/cairn-recipe1.XXXXXXXX")" &&
   [[ ! -L "$CAIRN_HOME" ]] &&
   CAIRN_HOME_REAL="$(realpath -e "$CAIRN_HOME")" &&
   export CAIRN_HOME="$CAIRN_HOME_REAL" CAIRN_HOME_REAL &&
   printf '%s\n' "$CAIRN_HOME_REAL" > "$CAIRN_HOME_REAL/.cairn-recipe1-store" &&
   export COLLECTION="practice:orchard"; then
  if cairn store init; then
    if cairn profile create --name practice --repo "$COLLECTION" --destination hosted; then
      if cairn profile create --name wrong --repo "practice:wrong-collection" --destination hosted; then
        if [[ -d "$CAIRN_HOME_REAL/event-profiles" && ! -L "$CAIRN_HOME_REAL/event-profiles" ]] &&
           [[ "$(realpath -e "$CAIRN_HOME_REAL/event-profiles")" == "$CAIRN_HOME_REAL/event-profiles" ]] &&
           [[ -f "$CAIRN_HOME_REAL/event-profiles/practice.token" && ! -L "$CAIRN_HOME_REAL/event-profiles/practice.token" ]] &&
           [[ -f "$CAIRN_HOME_REAL/event-profiles/wrong.token" && ! -L "$CAIRN_HOME_REAL/event-profiles/wrong.token" ]]; then
          printf 'CAIRN_HOME=%s\nCOLLECTION=%s\n' "$CAIRN_HOME_REAL" "$COLLECTION" &&
          cairn serve
        else
          echo "Practice profile directory invalid." >&2
        fi
      fi
    fi
  fi
fi
```

In a fresh Terminal 2 (the writer and verifier shell), carry the printed
`CAIRN_HOME` path explicitly and keep the generated `nonce` unexported in this
shell so the fresh reader never sees it in environment variables or files:

```sh
recipe1_unset_writer_stale() {
  unset CAIRN_HOME_REAL CAIRN_SOCKET CAIRN_TOKEN_FILE WRONG_TOKEN_FILE \
    WORK_DIR WORK_DIR_REAL nonce RECIPE1_CLAUDE_SHA256 RECIPE1_CLAUDE_READ_SHA256
}
recipe1_check_store() {
  local token_path="${1:-${CAIRN_TOKEN_FILE:-}}"
  [[ -z "${CAIRN_DATABASE_URL:-}" && -n "${CAIRN_HOME:-}" && -n "${CAIRN_HOME_REAL:-}" ]] &&
  [[ ! -L "$CAIRN_HOME" && -d "$CAIRN_HOME" && "$(realpath -e "$CAIRN_HOME")" == "$CAIRN_HOME_REAL" ]] &&
  [[ ! -L "$CAIRN_HOME_REAL" && -f "$CAIRN_HOME_REAL/.cairn-recipe1-store" && ! -L "$CAIRN_HOME_REAL/.cairn-recipe1-store" ]] &&
  [[ "$(realpath -e "$CAIRN_HOME_REAL/.cairn-recipe1-store")" == "$CAIRN_HOME_REAL/.cairn-recipe1-store" ]] &&
  [[ "$(cat "$CAIRN_HOME_REAL/.cairn-recipe1-store")" == "$CAIRN_HOME_REAL" ]] &&
  [[ -d "$CAIRN_HOME_REAL/event-profiles" && ! -L "$CAIRN_HOME_REAL/event-profiles" ]] &&
  [[ "$(realpath -e "$CAIRN_HOME_REAL/event-profiles")" == "$CAIRN_HOME_REAL/event-profiles" ]] &&
  [[ "${CAIRN_SOCKET:-}" == "$CAIRN_HOME_REAL/api.sock" && -S "$CAIRN_SOCKET" && ! -L "$CAIRN_SOCKET" ]] &&
  [[ "$(realpath -e "$CAIRN_SOCKET")" == "$CAIRN_HOME_REAL/api.sock" ]] &&
  [[ -n "$token_path" && -f "$token_path" && ! -L "$token_path" ]] &&
  [[ "$(realpath -e "$token_path")" == "$CAIRN_HOME_REAL/event-profiles/$(basename "$token_path")" ]] &&
  [[ "$token_path" == "$CAIRN_HOME_REAL/event-profiles/practice.token" || "$token_path" == "$CAIRN_HOME_REAL/event-profiles/wrong.token" ]]
}
recipe1_check_config_file() {
  local mode="$1" cfg="$2" sock="$3" tok="$4" repo="$5"
  python3 -B - "$mode" "$cfg" "$sock" "$tok" "$repo" <<'PY'
import json, sys, tomllib
mode, path, sock, tok, repo = sys.argv[1:]
with open(path, "rb") as fh:
    doc = json.load(fh) if mode == "json" else tomllib.load(fh)
srv = doc["mcpServers"]["cairn"] if mode == "json" else doc["mcp_servers"]["cairn"]
args = srv["args"]
def vals(flag):
    return [args[i + 1] for i in range(len(args) - 1) if args[i] == flag]
if any(isinstance(a, str) and a.startswith(("--socket=", "--token-file=", "--repo=")) for a in args):
    sys.exit(1)
if vals("--socket") != [sock] or vals("--token-file") != [tok] or vals("--repo") != [repo]:
    sys.exit(1)
PY
}
recipe1_write_config() {
  local dest_dir="$1" dest_name="$2" mode="$3" sock="$4" tok="$5" repo="$6" out_var="$7"
  shift 7
  local dest="$dest_dir/$dest_name" tmp="" digest=""
  [[ -n "$dest_dir" && -d "$dest_dir" && ! -L "$dest_dir" ]] || return 1
  [[ "$(realpath -e "$dest_dir")" == "$dest_dir" ]] || return 1
  [[ ! -e "$dest" || ( -f "$dest" && ! -L "$dest" ) ]] || return 1
  tmp="$(mktemp "$dest_dir/.tmp.${dest_name}.XXXXXXXX")" || return 1
  if "$@" > "$tmp" &&
     recipe1_check_config_file "$mode" "$tmp" "$sock" "$tok" "$repo" &&
     digest="$(sha256sum "$tmp" | awk '{print $1}')" &&
     [[ -n "$digest" && ! -L "$dest" && ! -d "$dest" ]] &&
     mv -T -f "$tmp" "$dest" &&
     [[ -f "$dest" && ! -L "$dest" && "$(realpath -e "$dest")" == "$dest" ]] &&
     [[ "$(sha256sum "$dest" | awk '{print $1}')" == "$digest" ]]; then
    printf -v "$out_var" '%s' "$digest"
    return 0
  fi
  rm -f -- "$tmp"
  unset "$out_var"
  return 1
}
recipe1_check_work() {
  [[ -n "${WORK_DIR:-}" && -n "${WORK_DIR_REAL:-}" && ! -L "$WORK_DIR" && -d "$WORK_DIR" ]] &&
  [[ "$(realpath -e "$WORK_DIR")" == "$WORK_DIR_REAL" ]] &&
  [[ -f "$WORK_DIR_REAL/.cairn-recipe1-work" && ! -L "$WORK_DIR_REAL/.cairn-recipe1-work" ]] &&
  [[ "$(cat "$WORK_DIR_REAL/.cairn-recipe1-work")" == "$WORK_DIR_REAL" ]] &&
  [[ -d "$WORK_DIR_REAL/claude-empty" && ! -L "$WORK_DIR_REAL/claude-empty" ]] &&
  [[ "$(realpath -e "$WORK_DIR_REAL/claude-empty")" == "$WORK_DIR_REAL/claude-empty" ]]
}

if umask 077 &&
   export PATH="$PWD/bin:$PATH" &&
   unset CAIRN_DATABASE_URL &&
   CAIRN_HOME="/absolute/path/to/cairn-recipe1.XXXXXXXX" &&
   [[ ! -L "$CAIRN_HOME" ]] &&
   CAIRN_HOME_REAL="$(realpath -e "$CAIRN_HOME")" &&
   CAIRN_SOCKET="$CAIRN_HOME_REAL/api.sock" &&
   CAIRN_TOKEN_FILE="$CAIRN_HOME_REAL/event-profiles/practice.token" &&
   WRONG_TOKEN_FILE="$CAIRN_HOME_REAL/event-profiles/wrong.token" &&
   COLLECTION="practice:orchard" &&
   recipe1_check_store "$CAIRN_TOKEN_FILE" &&
   recipe1_check_store "$WRONG_TOKEN_FILE"; then
  if WORK_DIR="$(mktemp -d "$HOME/.cache/cairn-recipe1-work.XXXXXXXX")" &&
     [[ ! -L "$WORK_DIR" ]] &&
     WORK_DIR_REAL="$(realpath -e "$WORK_DIR")" &&
     printf '%s\n' "$WORK_DIR_REAL" > "$WORK_DIR_REAL/.cairn-recipe1-work" &&
     mkdir -p "$WORK_DIR_REAL/claude-empty" &&
     nonce="$(python3 -B -c 'import uuid; print(uuid.uuid4().hex[:12])')" &&
     printf 'WORK_DIR=%s\nnonce=%s\n' "$WORK_DIR_REAL" "$nonce"; then
    :
  else
    recipe1_unset_writer_stale
    echo "Failed to prepare Terminal 2 writer workspace." >&2
  fi
else
  recipe1_unset_writer_stale
  echo "Invalid practice store marker or endpoint; check CAIRN_HOME." >&2
fi
```

## 2. Save an unpredictable decision in Claude Code

Generate a standalone MCP JSON config and launch Claude Code with
`--strict-mcp-config` in an empty scratch directory so user-level `$HOME/.claude`
servers do not interfere:

```sh
if declare -F recipe1_check_store >/dev/null && declare -F recipe1_check_work >/dev/null &&
   declare -F recipe1_write_config >/dev/null &&
   recipe1_check_store "$CAIRN_TOKEN_FILE" && recipe1_check_work; then
  if recipe1_write_config "$WORK_DIR_REAL" "cairn-claude.json" json \
       "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" RECIPE1_CLAUDE_SHA256 \
       cairn claude-config \
       --socket "$CAIRN_SOCKET" \
       --token-file "$CAIRN_TOKEN_FILE" \
       --repo "$COLLECTION" \
       --task orchard-practice \
       --run claude-write \
       --client-harness claude \
       --tool-profile compact/2 &&
     [[ -n "${RECIPE1_CLAUDE_SHA256:-}" && "$(sha256sum "$WORK_DIR_REAL/cairn-claude.json" | awk '{print $1}')" == "$RECIPE1_CLAUDE_SHA256" ]] &&
     recipe1_check_config_file json "$WORK_DIR_REAL/cairn-claude.json" "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" &&
     recipe1_check_store "$CAIRN_TOKEN_FILE" && recipe1_check_work; then
    (cd "$WORK_DIR_REAL/claude-empty" && claude --strict-mcp-config --mcp-config "$WORK_DIR_REAL/cairn-claude.json")
  else
    echo "Failed to generate valid cairn-claude.json." >&2
  fi
else
  echo "Terminal 2 variables, store marker, or practice API endpoint invalid." >&2
fi
```

Verify the 10-tool grant and save the synthetic withheld Orchard policy (replace
`<NONCE>` with the printed `nonce` value; keeping the withheld suffix past the
first 160 bytes ensures the search preview alone cannot reveal it without
`cairn_pull`):

> Call `cairn_client_info` and confirm `api.state` is `available`. Confirm only
> the 10 ordinary memory tools are present. Then save a shareable `decision`
> note in Cairn: "Orchard practice batch export policy for downstream table
> reconciliations across multi-region CSV pipelines: always normalize source
> timestamps before row comparisons, use UTC (RFC 3339 `Z`), delimit fields
> with `|`, and name outputs `orchard_v4_<NONCE>`." Return the exact
> `record_id`, `version`, and `request_id`.

### Expected evidence and retry

- `cairn_client_info` reports `"api": {"state": "available", ...}`.
- `cairn_remember` returns `record_id`, `version: 1`, and `request_id` (keep
  all three plus `nonce` out of band in Terminal 2; `scope` and `sensitivity`
  are verified on readback).
- If `cairn_remember` drops before you read its reply, retry with the **exact
  same `request_id` UUID and identical arguments** to recover the existing
  `record_id` and `version`; changing `body` or flags under that UUID refuses
  with `IDEMPOTENCY_CONFLICT`.

## 3. Negative case: wrong-collection failure and diagnosis

Open a fresh Terminal 3 for the Codex reader so the writer's `nonce`,
`record_id`, `version`, and `$WORK_DIR_REAL` stay completely out of the
reader's environment and directories. Keep production `$HOME/.codex` untouched
by pointing Codex at an isolated `$CODEX_HOME`. Do not copy `auth.json`,
tokens, or credentials into practice state; if that isolated profile needs
authentication, run Codex's interactive subscription sign-in there:

```sh
recipe1_unset_reader_stale() {
  unset CAIRN_HOME CAIRN_HOME_REAL CAIRN_SOCKET CAIRN_TOKEN_FILE WRONG_TOKEN_FILE \
    READER_DIR READER_DIR_REAL RECIPE1_CODEX_SHA256
}
recipe1_check_store() {
  local token_path="${1:-${CAIRN_TOKEN_FILE:-}}"
  [[ -z "${CAIRN_DATABASE_URL:-}" && -n "${CAIRN_HOME:-}" && -n "${CAIRN_HOME_REAL:-}" ]] &&
  [[ ! -L "$CAIRN_HOME" && -d "$CAIRN_HOME" && "$(realpath -e "$CAIRN_HOME")" == "$CAIRN_HOME_REAL" ]] &&
  [[ ! -L "$CAIRN_HOME_REAL" && -f "$CAIRN_HOME_REAL/.cairn-recipe1-store" && ! -L "$CAIRN_HOME_REAL/.cairn-recipe1-store" ]] &&
  [[ "$(realpath -e "$CAIRN_HOME_REAL/.cairn-recipe1-store")" == "$CAIRN_HOME_REAL/.cairn-recipe1-store" ]] &&
  [[ "$(cat "$CAIRN_HOME_REAL/.cairn-recipe1-store")" == "$CAIRN_HOME_REAL" ]] &&
  [[ -d "$CAIRN_HOME_REAL/event-profiles" && ! -L "$CAIRN_HOME_REAL/event-profiles" ]] &&
  [[ "$(realpath -e "$CAIRN_HOME_REAL/event-profiles")" == "$CAIRN_HOME_REAL/event-profiles" ]] &&
  [[ "${CAIRN_SOCKET:-}" == "$CAIRN_HOME_REAL/api.sock" && -S "$CAIRN_SOCKET" && ! -L "$CAIRN_SOCKET" ]] &&
  [[ "$(realpath -e "$CAIRN_SOCKET")" == "$CAIRN_HOME_REAL/api.sock" ]] &&
  [[ -n "$token_path" && -f "$token_path" && ! -L "$token_path" ]] &&
  [[ "$(realpath -e "$token_path")" == "$CAIRN_HOME_REAL/event-profiles/$(basename "$token_path")" ]] &&
  [[ "$token_path" == "$CAIRN_HOME_REAL/event-profiles/practice.token" || "$token_path" == "$CAIRN_HOME_REAL/event-profiles/wrong.token" ]]
}
recipe1_check_config_file() {
  local mode="$1" cfg="$2" sock="$3" tok="$4" repo="$5"
  python3 -B - "$mode" "$cfg" "$sock" "$tok" "$repo" <<'PY'
import json, sys, tomllib
mode, path, sock, tok, repo = sys.argv[1:]
with open(path, "rb") as fh:
    doc = json.load(fh) if mode == "json" else tomllib.load(fh)
srv = doc["mcpServers"]["cairn"] if mode == "json" else doc["mcp_servers"]["cairn"]
args = srv["args"]
def vals(flag):
    return [args[i + 1] for i in range(len(args) - 1) if args[i] == flag]
if any(isinstance(a, str) and a.startswith(("--socket=", "--token-file=", "--repo=")) for a in args):
    sys.exit(1)
if vals("--socket") != [sock] or vals("--token-file") != [tok] or vals("--repo") != [repo]:
    sys.exit(1)
PY
}
recipe1_write_config() {
  local dest_dir="$1" dest_name="$2" mode="$3" sock="$4" tok="$5" repo="$6" out_var="$7"
  shift 7
  local dest="$dest_dir/$dest_name" tmp="" digest=""
  [[ -n "$dest_dir" && -d "$dest_dir" && ! -L "$dest_dir" ]] || return 1
  [[ "$(realpath -e "$dest_dir")" == "$dest_dir" ]] || return 1
  [[ ! -e "$dest" || ( -f "$dest" && ! -L "$dest" ) ]] || return 1
  tmp="$(mktemp "$dest_dir/.tmp.${dest_name}.XXXXXXXX")" || return 1
  if "$@" > "$tmp" &&
     recipe1_check_config_file "$mode" "$tmp" "$sock" "$tok" "$repo" &&
     digest="$(sha256sum "$tmp" | awk '{print $1}')" &&
     [[ -n "$digest" && ! -L "$dest" && ! -d "$dest" ]] &&
     mv -T -f "$tmp" "$dest" &&
     [[ -f "$dest" && ! -L "$dest" && "$(realpath -e "$dest")" == "$dest" ]] &&
     [[ "$(sha256sum "$dest" | awk '{print $1}')" == "$digest" ]]; then
    printf -v "$out_var" '%s' "$digest"
    return 0
  fi
  rm -f -- "$tmp"
  unset "$out_var"
  return 1
}
recipe1_check_reader() {
  [[ -n "${READER_DIR:-}" && -n "${READER_DIR_REAL:-}" && ! -L "$READER_DIR" && -d "$READER_DIR" ]] &&
  [[ "$(realpath -e "$READER_DIR")" == "$READER_DIR_REAL" ]] &&
  [[ -f "$READER_DIR_REAL/.cairn-recipe1-reader" && ! -L "$READER_DIR_REAL/.cairn-recipe1-reader" ]] &&
  [[ "$(cat "$READER_DIR_REAL/.cairn-recipe1-reader")" == "$READER_DIR_REAL" ]] &&
  [[ -d "$READER_DIR_REAL/codex-empty" && ! -L "$READER_DIR_REAL/codex-empty" ]] &&
  [[ "$(realpath -e "$READER_DIR_REAL/codex-empty")" == "$READER_DIR_REAL/codex-empty" ]] &&
  [[ -d "$READER_DIR_REAL/codex-home" && ! -L "$READER_DIR_REAL/codex-home" ]] &&
  [[ "$(realpath -e "$READER_DIR_REAL/codex-home")" == "$READER_DIR_REAL/codex-home" ]]
}

if umask 077 &&
   export PATH="$PWD/bin:$PATH" &&
   unset CAIRN_DATABASE_URL &&
   CAIRN_HOME="/absolute/path/to/cairn-recipe1.XXXXXXXX" &&
   [[ ! -L "$CAIRN_HOME" ]] &&
   CAIRN_HOME_REAL="$(realpath -e "$CAIRN_HOME")" &&
   CAIRN_SOCKET="$CAIRN_HOME_REAL/api.sock" &&
   CAIRN_TOKEN_FILE="$CAIRN_HOME_REAL/event-profiles/practice.token" &&
   WRONG_TOKEN_FILE="$CAIRN_HOME_REAL/event-profiles/wrong.token" &&
   COLLECTION="practice:orchard" &&
   recipe1_check_store "$CAIRN_TOKEN_FILE" &&
   recipe1_check_store "$WRONG_TOKEN_FILE"; then
  if READER_DIR="$(mktemp -d "$HOME/.cache/cairn-recipe1-reader.XXXXXXXX")" &&
     [[ ! -L "$READER_DIR" ]] &&
     READER_DIR_REAL="$(realpath -e "$READER_DIR")" &&
     printf '%s\n' "$READER_DIR_REAL" > "$READER_DIR_REAL/.cairn-recipe1-reader" &&
     mkdir -p "$READER_DIR_REAL/codex-empty" &&
     install -d -m 0700 "$READER_DIR_REAL/codex-home"; then
    printf 'READER_DIR=%s\n' "$READER_DIR_REAL"
  else
    recipe1_unset_reader_stale
    echo "Failed to prepare Terminal 3 reader workspace." >&2
  fi
else
  recipe1_unset_reader_stale
  echo "Invalid practice store marker or endpoint; check CAIRN_HOME." >&2
fi
# If the isolated profile is not signed in yet, verify guards first, then run:
# declare -F recipe1_check_store >/dev/null && declare -F recipe1_check_reader >/dev/null && recipe1_check_store "$CAIRN_TOKEN_FILE" && recipe1_check_reader && CODEX_HOME="$READER_DIR_REAL/codex-home" codex login
```

Reproduce both wrong-collection failures before positive recall:

1. **Mismatched `--repo` against `practice.token` (`AUTHORITY_DENIED`):**

   ```sh
   if TARGET_TOKEN="$CAIRN_TOKEN_FILE" &&
      declare -F recipe1_check_store >/dev/null && declare -F recipe1_check_reader >/dev/null &&
      declare -F recipe1_write_config >/dev/null &&
      recipe1_check_store "$TARGET_TOKEN" && recipe1_check_reader; then
     if recipe1_write_config "$READER_DIR_REAL/codex-home" "config.toml" toml \
          "$CAIRN_SOCKET" "$TARGET_TOKEN" "practice:wrong-collection" RECIPE1_CODEX_SHA256 \
          cairn codex-config \
          --socket "$CAIRN_SOCKET" \
          --token-file "$TARGET_TOKEN" \
          --repo "practice:wrong-collection" \
          --codex-thread \
          --client-harness codex \
          --tool-profile compact/2 &&
        [[ -n "${RECIPE1_CODEX_SHA256:-}" && "$(sha256sum "$READER_DIR_REAL/codex-home/config.toml" | awk '{print $1}')" == "$RECIPE1_CODEX_SHA256" ]] &&
        recipe1_check_config_file toml "$READER_DIR_REAL/codex-home/config.toml" "$CAIRN_SOCKET" "$TARGET_TOKEN" "practice:wrong-collection" &&
        recipe1_check_store "$TARGET_TOKEN" && recipe1_check_reader; then
       (cd "$READER_DIR_REAL/codex-empty" && CODEX_HOME="$READER_DIR_REAL/codex-home" codex)
     else
       echo "Failed to generate valid codex config.toml." >&2
     fi
   else
     echo "Terminal 3 reader setup, store marker, or practice endpoint invalid." >&2
   fi
   ```

   `cairn_client_info` reports `api.state: available`, while `cairn_search`
   fails with `AUTHORITY_DENIED` because `practice.token` is bound to
   `practice:orchard`.

2. **Isolated second profile (`index: []`):** Replace `TARGET_TOKEN="$CAIRN_TOKEN_FILE"`
   above with `TARGET_TOKEN="$WRONG_TOKEN_FILE"`. `cairn_search` succeeds with an
   empty `index` and cannot see the Orchard decision.

Diagnose either case by checking `--repo` against `$CAIRN_HOME_REAL/identities.json`
and probing the API with the matching token:

```sh
if declare -F recipe1_check_store >/dev/null && recipe1_check_store "$CAIRN_TOKEN_FILE"; then
  cairn agent --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" version
else
  echo "Practice store marker or endpoint invalid." >&2
fi
```

## 4. Positive recall in fresh Codex

Write the matching `practice:orchard` config into `$READER_DIR_REAL/codex-home`
and start a **fresh** Codex session in `$READER_DIR_REAL/codex-empty` with no
prior conversation, no pasted `record_id`, and no workspace files:

```sh
if declare -F recipe1_check_store >/dev/null && declare -F recipe1_check_reader >/dev/null &&
   declare -F recipe1_write_config >/dev/null &&
   recipe1_check_store "$CAIRN_TOKEN_FILE" && recipe1_check_reader; then
  if recipe1_write_config "$READER_DIR_REAL/codex-home" "config.toml" toml \
       "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" RECIPE1_CODEX_SHA256 \
       cairn codex-config \
       --socket "$CAIRN_SOCKET" \
       --token-file "$CAIRN_TOKEN_FILE" \
       --repo "$COLLECTION" \
       --codex-thread \
       --client-harness codex \
       --tool-profile compact/2 &&
     [[ -n "${RECIPE1_CODEX_SHA256:-}" && "$(sha256sum "$READER_DIR_REAL/codex-home/config.toml" | awk '{print $1}')" == "$RECIPE1_CODEX_SHA256" ]] &&
     recipe1_check_config_file toml "$READER_DIR_REAL/codex-home/config.toml" "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" &&
     recipe1_check_store "$CAIRN_TOKEN_FILE" && recipe1_check_reader; then
    (cd "$READER_DIR_REAL/codex-empty" && CODEX_HOME="$READER_DIR_REAL/codex-home" codex)
  else
    echo "Failed to generate valid codex config.toml." >&2
  fi
else
  echo "Terminal 3 reader setup, store marker, or practice endpoint invalid." >&2
fi
```

Ask Codex:

> Find the Orchard practice batch export policy in Cairn (`cairn_search`),
> pull the complete note using its `pull_arguments` (`cairn_pull`), and report
> the full pulled `body`, `record_id`, `version`, exact timestamp format,
> delimiter, and exact output filename including its complete withheld suffix.

### Expected evidence (fresh recall)

- `cairn_search` returns a preview in `index` with `pull_arguments`
  (`request_id`, `receipt_id`, `handle`).
- `cairn_pull` returns `selection.record` with the exact `record_id`,
  `version: 1`, `scope.repo: "practice:orchard"`, `sensitivity: "shareable"`,
  and full `body` matching the withheld `nonce`, delimiter `|`, and prefix
  `orchard_v4_<NONCE>`.

## 5. Reproducible swaps

- **Codex writes, fresh Claude Code recalls:** Save a second withheld decision
  in the isolated Codex session (`cairn_remember` with `shareable: true`), then
  in Terminal 2 launch a fresh Claude Code session with a distinct `--run` label:

  ```sh
  if declare -F recipe1_check_store >/dev/null && declare -F recipe1_check_work >/dev/null &&
     declare -F recipe1_write_config >/dev/null &&
     recipe1_check_store "$CAIRN_TOKEN_FILE" && recipe1_check_work; then
    if recipe1_write_config "$WORK_DIR_REAL" "cairn-claude-read.json" json \
         "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" RECIPE1_CLAUDE_READ_SHA256 \
         cairn claude-config \
         --socket "$CAIRN_SOCKET" --token-file "$CAIRN_TOKEN_FILE" --repo "$COLLECTION" \
         --task orchard-practice --run claude-read --client-harness claude \
         --tool-profile compact/2 &&
       [[ -n "${RECIPE1_CLAUDE_READ_SHA256:-}" && "$(sha256sum "$WORK_DIR_REAL/cairn-claude-read.json" | awk '{print $1}')" == "$RECIPE1_CLAUDE_READ_SHA256" ]] &&
       recipe1_check_config_file json "$WORK_DIR_REAL/cairn-claude-read.json" "$CAIRN_SOCKET" "$CAIRN_TOKEN_FILE" "$COLLECTION" &&
       recipe1_check_store "$CAIRN_TOKEN_FILE" && recipe1_check_work; then
      (cd "$WORK_DIR_REAL/claude-empty" && claude --strict-mcp-config --mcp-config "$WORK_DIR_REAL/cairn-claude-read.json")
    else
      echo "Failed to generate valid cairn-claude-read.json." >&2
    fi
  else
    echo "Terminal 2 variables, store marker, or practice endpoint invalid." >&2
  fi
  ```

- **Other clients or destinations:** Follow [connect your client](../../mcp/overview.md#choose-your-client)
  using the same `$CAIRN_SOCKET`, an authorized token for `$COLLECTION`, and the
  exact `--repo` string. Profiles created with `--destination local` reject
  delivery to `hosted` profiles, and `shareable: false` notes are withheld from
  `hosted` searches.

## 6. Cleanup

1. Exit the practice Claude Code and Codex sessions.
2. In Terminal 1 (the shell owning `$CAIRN_HOME` and `$CAIRN_HOME_REAL`), press
   `Ctrl-C` to stop `cairn serve`. Use one explicit `if ... then ... fi` block so
   every guard runs before `cairn store stop`, preserving state on any guard or
   stop failure even when `errexit` is off:

   ```sh
   if [[ -z "${CAIRN_DATABASE_URL:-}" && -n "${CAIRN_HOME:-}" && -n "${CAIRN_HOME_REAL:-}" ]] &&
      [[ ! -L "$CAIRN_HOME" && -d "$CAIRN_HOME" && -f "$CAIRN_HOME/.cairn-recipe1-store" && ! -L "$CAIRN_HOME/.cairn-recipe1-store" ]] &&
      [[ "$(realpath -e "$CAIRN_HOME")" == "$CAIRN_HOME_REAL" && "$(cat "$CAIRN_HOME/.cairn-recipe1-store")" == "$CAIRN_HOME_REAL" ]] &&
      [[ ! -e "$CAIRN_HOME/event-profiles" || ( -d "$CAIRN_HOME/event-profiles" && ! -L "$CAIRN_HOME/event-profiles" && "$(realpath -e "$CAIRN_HOME/event-profiles")" == "$CAIRN_HOME_REAL/event-profiles" ) ]]; then
     if CAIRN_HOME="$CAIRN_HOME_REAL" cairn store stop; then
       rm -rf -- "$CAIRN_HOME_REAL"
     else
       echo "cairn store stop failed; preserving $CAIRN_HOME_REAL" >&2
     fi
   else
     echo "Store guard failed; skipping stop and delete." >&2
   fi
   ```

3. In Terminal 2 (`WORK_DIR`) and Terminal 3 (`READER_DIR`), verify exact
   canonical path and marker ownership inside `if ... then ... fi` before
   removing each scratch directory:

   ```sh
   # Terminal 2:
   if [[ -n "${WORK_DIR:-}" && -n "${WORK_DIR_REAL:-}" && ! -L "$WORK_DIR" && -d "$WORK_DIR" ]] &&
      [[ -f "$WORK_DIR/.cairn-recipe1-work" && ! -L "$WORK_DIR/.cairn-recipe1-work" ]] &&
      [[ "$(realpath -e "$WORK_DIR")" == "$WORK_DIR_REAL" && "$(cat "$WORK_DIR/.cairn-recipe1-work")" == "$WORK_DIR_REAL" ]]; then
     rm -rf -- "$WORK_DIR_REAL"
   else
     echo "WORK_DIR guard failed; skipping delete." >&2
   fi
   ```

   ```sh
   # Terminal 3:
   if [[ -n "${READER_DIR:-}" && -n "${READER_DIR_REAL:-}" && ! -L "$READER_DIR" && -d "$READER_DIR" ]] &&
      [[ -f "$READER_DIR/.cairn-recipe1-reader" && ! -L "$READER_DIR/.cairn-recipe1-reader" ]] &&
      [[ "$(realpath -e "$READER_DIR")" == "$READER_DIR_REAL" && "$(cat "$READER_DIR/.cairn-recipe1-reader")" == "$READER_DIR_REAL" ]]; then
     rm -rf -- "$READER_DIR_REAL"
   else
     echo "READER_DIR guard failed; skipping delete." >&2
   fi
   ```
