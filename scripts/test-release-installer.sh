#!/bin/sh
# Exercise the shipped installer with deterministic release responses.
set -eu

cd "$(dirname "$0")/.."
repository=$PWD
installer=$repository/install.sh
scratch=$(mktemp -d)
trap 'chmod -R u+rwx "$scratch" 2>/dev/null || :; rm -rf "$scratch"' 0
trap 'exit 1' HUP INT TERM

mkdir "$scratch/bin" "$scratch/assets" "$scratch/payload" "$scratch/home" "$scratch/retry-cwd"
export RELEASE_FIXTURE="$scratch"
export FIXTURE_PYTHON FIXTURE_TAR
FIXTURE_PYTHON=$(command -v python3)
FIXTURE_TAR=$(command -v tar)
export PATH="$scratch/bin:$PATH"
# Keep the real home out of reach if a printed command drops a destination.
export HOME="$scratch/home"
export CAIRN_INSTALL_DIR="$scratch/install dir"
export CAIRN_PG_BIN="$scratch/no-postgres"
export CAIRN_HOME="$scratch/cairn-home"
unset CAIRN_RELEASE_URL
semantic_dir=$CAIRN_HOME/semantic-rust

# The semantic member carries the real staging script. Its build receipt is
# deliberately wrong, so a real staging run (REAL_STAGE=1) fails its integrity check.
mkdir -p "$scratch/payload/semantic/scripts" "$scratch/payload/semantic/build"
cp scripts/semantic_package.py "$scratch/payload/semantic/scripts/"
printf '%s\n' '{"schema":"altered","target":"x86_64-unknown-linux-gnu"}' > "$scratch/payload/semantic/build/build.json"
printf '%s\n' '{}' > "$scratch/payload/semantic/provenance.json"

cat > "$scratch/bin/curl" <<'CURL'
#!/bin/sh
set -eu
test "${NETWORK_FAILURE:-0}" = 0 || exit 7
# The retry command printed by the installer fetches the installer itself.
if [ "$#" -eq 2 ] && [ "$1" = -fsSL ]; then
    printf '%s\n' "$2" >> "$RELEASE_FIXTURE/requests"
    cat "$RELEASE_FIXTURE/assets/${2##*/}"
    exit
fi
case " $* " in
    *" --max-time "*) exit 28 ;;
    *" --connect-timeout 15 --speed-limit 1024 --speed-time 60 "*) ;;
    *) exit 2 ;;
esac
case "$*" in
    *"--proto =https --proto-redir =https"*) ;;
    *) exit 2 ;;
esac
while [ "$1" != --output ]; do shift; done
printf '%s\n' "$3" >> "$RELEASE_FIXTURE/requests"
cp "$RELEASE_FIXTURE/assets/${3##*/}" "$2"
CURL

cat > "$scratch/bin/uname" <<'UNAME'
#!/bin/sh
case "$1" in
    -s) printf '%s\n' Linux ;;
    -m) printf '%s\n' "${FIXTURE_MACHINE:-x86_64}" ;;
    *) exit 1 ;;
esac
UNAME

cat > "$scratch/bin/id" <<'ID'
#!/bin/sh
test "$*" = -u || exit 2
printf '%s\n' "${FIXTURE_UID:-1000}"
ID

cat > "$scratch/bin/tar" <<'TAR'
#!/bin/sh
case " $* " in
    *" -xzf "*) printf '%s\n' "$*" >> "$RELEASE_FIXTURE/unpacked" ;;
esac
exec "$FIXTURE_TAR" "$@"
TAR

# STAGE_STATUS selects the staging result: 0 succeeds, changed rewrites the
# active worker and then fails, and any other value is an exit status.
cat > "$scratch/bin/python3" <<'PYTHON'
#!/bin/sh
if [ -n "${FIXTURE_OLD_PYTHON:-}" ]; then
    case "$*" in
        -V) printf '%s\n' 'Python 3.10.12'; exit ;;
        *"sys.version_info < (3, 11)"*) exit 1 ;;
    esac
fi
case "$*" in
    *"semantic_package.py stage "*" --qualify --activate") ;;
    *) exec "$FIXTURE_PYTHON" "$@" ;;
esac
printf '%s\n' "$*" >> "$RELEASE_FIXTURE/stages"
test -z "${REAL_STAGE:-}" || exec "$FIXTURE_PYTHON" "$@"
destination=
previous=
for argument do
    [ "$previous" != --destination ] || destination=$argument
    previous=$argument
done
case "${STAGE_STATUS:-0}" in
    0) printf '%s\n' '{}' ;;
    4)
        printf '%s\n' 'semantic package refused: refusing semantic cutover: fixture identity' >&2
        exit 4 ;;
    changed)
        printf '%s\n' '{"mode":"changed"}' > "$destination/active-embed.json"
        printf '%s\n' 'semantic package refused: fixture failure after activation' >&2
        exit 1 ;;
    *)
        printf '%s\n' 'semantic package refused: fixture self-test failure' >&2
        exit "$STAGE_STATUS" ;;
esac
PYTHON

cat > "$scratch/bin/bwrap" <<'BWRAP'
#!/bin/sh
case "$*" in
    *"--unshare-all "*"--ro-bind /usr /usr "*" --proc /proc "*" -- /usr/bin/true") ;;
    *) exit 2 ;;
esac
if [ "${BWRAP_REFUSED:-0}" != 0 ]; then
    printf '%s\n' 'bwrap: setting up uid map: Permission denied' >&2
    exit 1
fi
BWRAP

cat > "$scratch/bin/readelf" <<'READELF'
#!/bin/sh
exit 0
READELF

chmod +x "$scratch/bin/"*

# Print a PATH with the fixture and system commands, except one command.
path_without() {
    directory=$scratch/without-$1
    if [ ! -d "$directory" ]; then
        mkdir "$directory"
        for command in "$scratch/bin/"* /usr/bin/* /bin/*; do
            name=${command##*/}
            if [ "$name" != "$1" ] && [ ! -e "$directory/$name" ]; then
                ln -s "$command" "$directory/$name"
            fi
        done
    fi
    printf '%s\n' "$directory"
}

make_archive() {
    set -- "$1" cairn cairn-lifecycle cairn-stage-lifecycle cairn-codex-launch cairn-campaign-launch cairn-term-launch
    contents=$1
    shift
    for binary do
        printf '%s\n' "$contents" > "$scratch/payload/$binary"
    done
    case "$contents" in
        plugins)
            cat > "$scratch/payload/cairn" <<'PLUGINS'
#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$RELEASE_FIXTURE/plugin-upgrade"
test "$*" = 'plugin upgrade --summary'
test "$0" = "$CAIRN_INSTALL_DIR/cairn"
# The new programs are in place before installations are upgraded.
test "$(cat "$CAIRN_INSTALL_DIR/cairn-lifecycle")" = plugins
if [ -n "${PLUGIN_UPGRADE_FAILURE:-}" ]; then
    printf '%s\n' 'Cairn plugin codex for /fixture/codex (codex-abc123): failed: fixture failure' >&2
    exit 1
fi
printf '%s\n' 'Cairn plugin codex for /fixture/codex (codex-abc123): upgraded'
PLUGINS
            ;;
        kept|kept-sandboxless|identity|incompatible)
            cat > "$scratch/payload/cairn" <<'CHECK'
#!/bin/sh
set -eu
test "$#" = 2
test "$1" = serve
test "$2" = --check-semantic-rust-config
test -f "$CAIRN_HOME/semantic-rust/active-embed.json"
test "$0" != "$CAIRN_INSTALL_DIR/cairn"
exit "${CHECK_RESULT:-0}"
CHECK
            ;;
    esac
    tar -czf "$scratch/assets/cairn-linux-amd64.tar.gz" -C "$scratch/payload" "$@" semantic
    tar -czf "$scratch/assets/cairn-linux-arm64.tar.gz" -C "$scratch/payload" "$@"
    cp "$installer" "$scratch/assets/install.sh"
    (
        cd "$scratch/assets"
        sha256sum cairn-linux-amd64.tar.gz cairn-linux-arm64.tar.gz install.sh > SHA256SUMS
    )
}

run() {
    rm -f "$scratch/stages" "$scratch/unpacked"
    sh "$installer" "$@" >"$scratch/result" 2>&1
}

expect_success() {
    if ! run "$@"; then
        cat "$scratch/result" >&2
        printf '%s\n' 'Unexpected installation failure' >&2
        exit 1
    fi
}

expect_failure() {
    expected=$1
    shift
    if run "$@"; then
        printf 'Unexpected installation success; expected %s\n' "$expected" >&2
        exit 1
    fi
    grep -F -- "$expected" "$scratch/result"
}

expect_line() {
    grep -Fx -- "$1" "$scratch/result"
}

reject_text() {
    if grep -F -- "$1" "$scratch/result"; then
        printf 'Unexpected installer output: %s\n' "$1" >&2
        exit 1
    fi
}

# The self-test ran once, with the expected destination and without reindexing.
expect_one_stage() {
    test "$(wc -l < "$scratch/stages")" -eq 1
    grep -F -- "--destination $semantic_dir --source-root " "$scratch/stages"
    if grep -F -- --allow-reindex "$scratch/stages"; then
        printf '%s\n' 'The installer authorized a reindex' >&2
        exit 1
    fi
}

# Neither the worker files nor the self-test were used.
expect_no_semantic_files() {
    test ! -e "$scratch/stages"
    if grep ' semantic$' "$scratch/unpacked"; then
        printf '%s\n' 'The installer unpacked the worker files' >&2
        exit 1
    fi
}

# Run a printed retry command without the original environment.
run_retry() {
    rm -f "$scratch/stages"
    if ! (cd "$scratch/retry-cwd" && env -u CAIRN_INSTALL_DIR -u CAIRN_HOME -u CAIRN_RELEASE_URL sh -c "$1") \
        >"$scratch/result" 2>&1; then
        cat "$scratch/result" >&2
        printf '%s\n' 'Unexpected retry failure' >&2
        exit 1
    fi
    test -z "$(ls -A "$scratch/retry-cwd")"
}

# Print the command on the line after the installer's retry instruction.
retry_command() {
    awk 'found { sub(/^  /, ""); print; exit } /run the installer again:$/ { found = 1 }' "$scratch/result"
}

# Write an active worker selection that the installer can verify.
make_selection() {
    mkdir -p "$semantic_dir"
    rm -f "$semantic_dir/active-embed.json" "$semantic_dir/active-selection.json"
    printf '%s\n' '{"mode":"embed"}' > "$semantic_dir/active-embed.json"
    printf '{"embed_model_sha256":"%s","embed_config":{"sha256":"%s"}}\n' \
        "$(printf '%s' model | sha256sum | awk '{ print $1 }')" \
        "$(sha256sum < "$semantic_dir/active-embed.json" | awk '{ print $1 }')" \
        > "$semantic_dir/active-selection.json"
    sha256sum "$semantic_dir/active-embed.json" "$semantic_dir/active-selection.json" > "$scratch/selection"
}

remove_selection() {
    rm -f "$semantic_dir/active-embed.json" "$semantic_dir/active-selection.json"
}

make_archive original
expect_success
expect_line 'Search by meaning is active for the next Cairn API start.'
grep -F "Add $CAIRN_INSTALL_DIR to PATH" "$scratch/result"
grep -F 'The managed store needs PostgreSQL 16+ with pgvector.' "$scratch/result"
grep -Fx 'https://github.com/halbritt/cairn/releases/latest/download/SHA256SUMS' "$scratch/requests"
reject_text 'Search by meaning is off'
expect_one_stage
grep ' semantic$' "$scratch/unpacked"
test -x "$CAIRN_INSTALL_DIR/cairn"
test -x "$CAIRN_INSTALL_DIR/cairn-term-launch"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = original
test "$(cat "$CAIRN_INSTALL_DIR/cairn-term-launch")" = original

make_archive upgrade
FIXTURE_MACHINE=aarch64 CAIRN_RELEASE_URL=https://release-fixture.invalid/ expect_success v0.1.0
grep -F 'The ARM64 release supports keyword search' "$scratch/result"
grep -Fx 'https://release-fixture.invalid/download/v0.1.0/cairn-linux-arm64.tar.gz' "$scratch/requests"
reject_text 'Search by meaning is off'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade
test "$(cat "$CAIRN_INSTALL_DIR/cairn-term-launch")" = upgrade

# Integrity failures refuse the install whether or not search by meaning can run.
make_archive corrupt
printf 'modified\n' >> "$scratch/assets/cairn-linux-amd64.tar.gz"
expect_failure 'checksum mismatch'
BWRAP_REFUSED=1 expect_failure 'checksum mismatch'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade
test "$(cat "$CAIRN_INSTALL_DIR/cairn-term-launch")" = upgrade
test ! -e "$scratch/stages"

# So does a worker package that fails the staging script's own integrity check.
make_archive altered-receipt
REAL_STAGE=1 expect_failure 'cairn install: search-by-meaning integrity check failed; no binaries were changed. See https://github.com/halbritt/cairn/blob/main/docs/install.md#when-the-installer-stops'
expect_line 'semantic package integrity check failed: unsupported build receipt'
reject_text 'Search by meaning is off'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade
test "$(cat "$CAIRN_INSTALL_DIR/cairn-term-launch")" = upgrade

# A failed self-test still installs Cairn with keyword search and a retry command.
make_archive unqualified
STAGE_STATUS=1 expect_success
expect_line 'Search by meaning is off. Keyword search works.'
expect_line "Reason: The worker's self-test or activation failed."
expect_line '  semantic package refused: fixture self-test failure'
expect_line 'See https://github.com/halbritt/cairn/blob/main/docs/install.md#if-search-by-meaning-is-off'
reject_text 'Search by meaning is active'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = unqualified
expect_one_stage
test ! -e "$semantic_dir/active-embed.json"
retry=$(retry_command)
test "$retry" = "curl -fsSL https://github.com/halbritt/cairn/releases/latest/download/install.sh | CAIRN_INSTALL_DIR='$CAIRN_INSTALL_DIR' CAIRN_HOME=$CAIRN_HOME sh"

# The retry command works from another directory without the original environment.
rm "$scratch/requests"
run_retry "$retry"
expect_line 'Search by meaning is active for the next Cairn API start.'
grep -Fx 'https://github.com/halbritt/cairn/releases/latest/download/install.sh' "$scratch/requests"
grep -Fx "Installed Cairn binaries in $CAIRN_INSTALL_DIR" "$scratch/result"
expect_one_stage

# A pinned release keeps its version and release root in the retry command.
rm "$scratch/requests"
STAGE_STATUS=1 CAIRN_RELEASE_URL=https://release-fixture.invalid/ expect_success v0.1.0
retry=$(retry_command)
test "$retry" = "curl -fsSL https://release-fixture.invalid/download/v0.1.0/install.sh | CAIRN_RELEASE_URL=https://release-fixture.invalid CAIRN_INSTALL_DIR='$CAIRN_INSTALL_DIR' CAIRN_HOME=$CAIRN_HOME sh -s -- v0.1.0"
rm "$scratch/requests"
run_retry "$retry"
expect_line 'Search by meaning is active for the next Cairn API start.'
grep -Fx 'https://release-fixture.invalid/download/v0.1.0/install.sh' "$scratch/requests"
grep -Fx 'https://release-fixture.invalid/download/v0.1.0/cairn-linux-amd64.tar.gz' "$scratch/requests"

# Destinations containing quotes and shell syntax stay one word with every awk.
mkdir "$scratch/awk-default"
for awk in mawk gawk busybox; do
    command -v "$awk" >/dev/null 2>&1 || continue
    mkdir -p "$scratch/awk-$awk"
    if [ "$awk" = busybox ]; then
        printf '#!/bin/sh\nexec busybox awk "$@"\n' > "$scratch/awk-$awk/awk"
        chmod +x "$scratch/awk-$awk/awk"
    else
        ln -s "$(command -v "$awk")" "$scratch/awk-$awk/awk"
    fi
done
for awk_dir in "$scratch"/awk-*; do
    quoted_home="$scratch/home's ';touch PWNED;' ${awk_dir##*/}"
    quoted_dir="$scratch/bin dir's \$(touch PWNED) ${awk_dir##*/}"
    PATH="$awk_dir:$PATH" CAIRN_HOME=$quoted_home CAIRN_INSTALL_DIR=$quoted_dir STAGE_STATUS=1 expect_success
    retry=$(retry_command)
    case "$retry" in
        *"CAIRN_INSTALL_DIR='$scratch/bin dir'\"'\"'s \$(touch PWNED) ${awk_dir##*/}' CAIRN_HOME='$scratch/home'\"'\"'s '\"'\"';touch PWNED;'\"'\"' ${awk_dir##*/}' sh") ;;
        *) printf 'Unexpected retry command with %s: %s\n' "${awk_dir##*/}" "$retry" >&2; exit 1 ;;
    esac
    run_retry "$retry"
    expect_line 'Search by meaning is active for the next Cairn API start.'
    grep -F -- "--destination $quoted_home/semantic-rust --source-root " "$scratch/stages"
    test "$(cat "$quoted_dir/cairn")" = unqualified
done

# A CAIRN_HOME that closes a quote and runs a command stays one word when pasted.
injected_home="$scratch/x';touch PWNED;'"
(
    unset CAIRN_INSTALL_DIR
    CAIRN_HOME=$injected_home STAGE_STATUS=1 expect_success
)
retry=$(retry_command)
test "$retry" = "curl -fsSL https://github.com/halbritt/cairn/releases/latest/download/install.sh | CAIRN_HOME='$scratch/x'\"'\"';touch PWNED;'\"'\"'' sh"
run_retry "$retry"
expect_line 'Search by meaning is active for the next Cairn API start.'
grep -F -- "--destination $injected_home/semantic-rust --source-root " "$scratch/stages"
test "$(cat "$HOME/.local/bin/cairn")" = unqualified

# Missing prerequisites install keyword search without the worker files or the self-test.
make_archive sandboxless
BWRAP_REFUSED=1 expect_success
expect_line 'Search by meaning is off. Keyword search works.'
expect_line "Reason: Bubblewrap could not start the unprivileged sandbox that the worker's self-test needs."
expect_line '  bwrap: setting up uid map: Permission denied'
grep -F 'scoped AppArmor profile' "$scratch/result"
grep -F 'docs/install.md#if-search-by-meaning-is-off' "$scratch/result"
test -n "$(retry_command)"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = sandboxless
expect_no_semantic_files

make_archive as-root
FIXTURE_UID=0 expect_success
expect_line 'Reason: The installer ran as root.'
expect_line 'Run the installer as your regular user.'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = as-root
expect_no_semantic_files

make_archive old-python
FIXTURE_OLD_PYTHON=1 expect_success
expect_line 'Reason: Search by meaning needs Python 3.11 or newer; python3 is Python 3.10.12.'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = old-python
expect_no_semantic_files

make_archive binutils-free
PATH=$(path_without readelf) expect_success
expect_line 'Reason: The readelf command is missing.'
expect_line '  sudo apt-get update && sudo apt-get install python3 binutils bubblewrap'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = binutils-free
expect_no_semantic_files

# A worker directory the installer cannot open leaves keyword search.
chmod 000 "$semantic_dir"
if [ ! -r "$semantic_dir" ]; then
    make_archive unreadable
    expect_success
    expect_line "Reason: Cannot open $semantic_dir."
    expect_line 'Search by meaning is off. Keyword search works.'
    test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = unreadable
    test ! -e "$scratch/stages"
fi
chmod 700 "$semantic_dir"

printf 'not a directory\n' > "$scratch/state-file"
make_archive uncreatable
CAIRN_HOME="$scratch/state-file" expect_success
expect_line "Reason: Cannot create $scratch/state-file/semantic-rust."
expect_line 'Search by meaning is off. Keyword search works.'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = uncreatable
expect_no_semantic_files

# An upgrade that cannot set up its worker keeps the worker that was already active.
make_selection
make_archive kept
STAGE_STATUS=1 expect_success
expect_line 'Search by meaning keeps the worker that was already active.'
expect_line 'The worker from this release was not set up.'
expect_line "Reason: The worker's self-test or activation failed."
expect_line '  https://github.com/halbritt/cairn/blob/main/docs/install.md#check-search-by-meaning'
expect_line 'To set up the worker from this release, fix the problem and run the installer again:'
reject_text 'Search by meaning is off'
sha256sum --check --strict --quiet "$scratch/selection"
cmp "$scratch/payload/cairn" "$CAIRN_INSTALL_DIR/cairn"
test "$(cat "$CAIRN_INSTALL_DIR/cairn-lifecycle")" = kept

make_archive kept-sandboxless
BWRAP_REFUSED=1 expect_success
expect_line 'Search by meaning keeps the worker that was already active.'
sha256sum --check --strict --quiet "$scratch/selection"
cmp "$scratch/payload/cairn" "$CAIRN_INSTALL_DIR/cairn"
test "$(cat "$CAIRN_INSTALL_DIR/cairn-lifecycle")" = kept-sandboxless

# A different model identity keeps the active worker and does not suggest a retry.
make_archive identity
STAGE_STATUS=4 expect_success
expect_line 'Search by meaning keeps the worker that was already active.'
expect_line 'Reason: The worker from this release has a different model identity than the one recorded for your index.'
expect_line '  https://github.com/halbritt/cairn/blob/main/docs/semantic-package.md#staging'
reject_text 'run the installer again:'
sha256sum --check --strict --quiet "$scratch/selection"
cmp "$scratch/payload/cairn" "$CAIRN_INSTALL_DIR/cairn"
test "$(cat "$CAIRN_INSTALL_DIR/cairn-lifecycle")" = identity

# Refuse incompatible upgrades before replacing any executable.
sha256sum "$CAIRN_INSTALL_DIR"/cairn* > "$scratch/installed-before"
make_archive incompatible
CHECK_RESULT=1 STAGE_STATUS=4 expect_failure 'new cairn cannot read the active worker configuration'
CHECK_RESULT=1 STAGE_STATUS=1 expect_failure 'new cairn cannot read the active worker configuration'
CHECK_RESULT=1 BWRAP_REFUSED=1 expect_failure 'new cairn cannot read the active worker configuration'
sha256sum --check --strict --quiet "$scratch/installed-before"
sha256sum --check --strict --quiet "$scratch/selection"

# A failure after the selection changed does not claim the earlier worker.
make_archive changed
STAGE_STATUS=changed expect_success
expect_line 'The search-by-meaning worker selection changed, but its activation reported an error.'
expect_line '  https://github.com/halbritt/cairn/blob/main/docs/install.md#check-search-by-meaning'
reject_text 'keeps the worker that was already active'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = changed

# An active worker that cannot be verified stops the install, even when
# search by meaning could not run anyway.
make_selection
printf '{}\n' > "$semantic_dir/active-embed.json"
make_archive unverified
expect_failure 'cannot verify the existing semantic selection'
BWRAP_REFUSED=1 expect_failure 'cannot verify the existing semantic selection'
FIXTURE_UID=0 expect_failure 'cannot verify the existing semantic selection'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = changed

make_selection
mv "$semantic_dir/active-embed.json" "$semantic_dir/linked-embed.json"
ln -s linked-embed.json "$semantic_dir/active-embed.json"
expect_failure 'cannot verify the existing semantic selection'
rm "$semantic_dir/active-embed.json" "$semantic_dir/linked-embed.json"

make_selection
PATH=$(path_without python3) expect_failure 'cannot verify the existing semantic selection without python3'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = changed
remove_selection

# Existing plugin installations move to the new cairn-lifecycle after the
# programs are replaced. Without an installation store nothing runs, and a
# failed upgrade is reported without failing the install.
make_archive plugins
rm -f "$scratch/plugin-upgrade"
expect_success
test ! -e "$scratch/plugin-upgrade"
printf '%s\n' 'not a store' > "$CAIRN_HOME/installations"
expect_success
test ! -e "$scratch/plugin-upgrade"
rm "$CAIRN_HOME/installations"
mkdir "$CAIRN_HOME/installations"
expect_success
test "$(cat "$scratch/plugin-upgrade")" = 'plugin upgrade --summary'
expect_line 'Cairn plugin codex for /fixture/codex (codex-abc123): upgraded'
PLUGIN_UPGRADE_FAILURE=1 expect_success
expect_line 'Cairn plugin installations were not all upgraded:'
expect_line 'Cairn plugin codex for /fixture/codex (codex-abc123): failed: fixture failure'
grep -F 'They keep their previous generation. Run cairn plugin status' "$scratch/result"
test "$(cat "$CAIRN_INSTALL_DIR/cairn-lifecycle")" = plugins
rmdir "$CAIRN_HOME/installations"
rm "$scratch/plugin-upgrade"
# Later checks expect the changed release to be installed.
make_archive changed
expect_success

make_archive duplicate
cat "$scratch/assets/SHA256SUMS" "$scratch/assets/SHA256SUMS" > "$scratch/duplicate"
mv "$scratch/duplicate" "$scratch/assets/SHA256SUMS"
expect_failure 'missing or ambiguous checksum'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = changed

rm "$scratch/requests"
FIXTURE_MACHINE=riscv64 expect_failure 'unsupported architecture'
CAIRN_RELEASE_URL=http://release-fixture.invalid expect_failure 'must be an HTTPS release root'
NETWORK_FAILURE=1 expect_failure 'could not download checksums'
test ! -e "$scratch/requests"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = changed

make_archive occupied
rm "$CAIRN_INSTALL_DIR/cairn-lifecycle"
mkdir "$CAIRN_INSTALL_DIR/cairn-lifecycle"
expect_failure 'destination is a directory'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = changed

printf '%s\n' 'Installer checks passed.'
