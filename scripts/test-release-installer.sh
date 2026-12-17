#!/bin/sh
# Exercise the shipped installer with deterministic release responses.
set -eu

cd "$(dirname "$0")/.."
installer=$PWD/install.sh
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' 0
trap 'exit 1' HUP INT TERM

mkdir "$scratch/bin" "$scratch/assets" "$scratch/payload" "$scratch/home"
mkdir -p "$scratch/payload/semantic/scripts"
export RELEASE_FIXTURE="$scratch"
export FIXTURE_PYTHON
FIXTURE_PYTHON=$(command -v python3)
export PATH="$scratch/bin:$PATH"
# Keep the real home out of reach if a printed command drops a destination.
export HOME="$scratch/home"
export CAIRN_INSTALL_DIR="$scratch/install dir"
export CAIRN_PG_BIN="$scratch/no-postgres"
export CAIRN_HOME="$scratch/cairn-home"
unset CAIRN_RELEASE_URL
semantic_dir=$CAIRN_HOME/semantic-rust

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
if [ "${FAIL_QUALIFICATION:-0}" != 0 ]; then
    printf '%s\n' 'semantic package refused: fixture self-test failure' >&2
    exit 1
fi
printf '%s\n' '{}'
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

# A PATH with the fixture commands and the system commands, except readelf.
mkdir "$scratch/no-readelf"
for command in "$scratch/bin/"* /usr/bin/* /bin/*; do
    name=${command##*/}
    if [ "$name" != readelf ] && [ ! -e "$scratch/no-readelf/$name" ]; then
        ln -s "$command" "$scratch/no-readelf/$name"
    fi
done

make_archive() {
    set -- "$1" cairn cairn-lifecycle cairn-stage-lifecycle cairn-codex-launch cairn-campaign-launch
    contents=$1
    shift
    for binary do
        printf '%s\n' "$contents" > "$scratch/payload/$binary"
    done
    tar -czf "$scratch/assets/cairn-linux-amd64.tar.gz" -C "$scratch/payload" "$@" semantic
    tar -czf "$scratch/assets/cairn-linux-arm64.tar.gz" -C "$scratch/payload" "$@"
    cp "$installer" "$scratch/assets/install.sh"
    (
        cd "$scratch/assets"
        sha256sum cairn-linux-amd64.tar.gz cairn-linux-arm64.tar.gz install.sh > SHA256SUMS
    )
}

run() {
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
    grep -F "$expected" "$scratch/result"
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

# Run a printed retry command from another directory without the original environment.
run_retry() {
    if ! (cd / && env -u CAIRN_INSTALL_DIR -u CAIRN_HOME -u CAIRN_RELEASE_URL sh -c "$1") >"$scratch/result" 2>&1; then
        cat "$scratch/result" >&2
        printf '%s\n' 'Unexpected retry failure' >&2
        exit 1
    fi
}

# Print the command on the line after the installer's retry instruction.
retry_command() {
    awk 'found { sub(/^  /, ""); print; exit } /run the installer again:$/ { found = 1 }' "$scratch/result"
}

# Write an active worker selection that the installer can verify.
make_selection() {
    mkdir -p "$semantic_dir"
    printf '%s\n' '{"mode":"embed"}' > "$semantic_dir/active-embed.json"
    printf '{"embed_model_sha256":"%s","embed_config":{"sha256":"%s"}}\n' \
        "$(printf '%s' model | sha256sum | awk '{ print $1 }')" \
        "$(sha256sum < "$semantic_dir/active-embed.json" | awk '{ print $1 }')" \
        > "$semantic_dir/active-selection.json"
    sha256sum "$semantic_dir/active-embed.json" "$semantic_dir/active-selection.json" > "$scratch/selection"
}

make_archive original
expect_success
expect_line 'Search by meaning is active for the next Cairn API start.'
grep -F "Add $CAIRN_INSTALL_DIR to PATH" "$scratch/result"
grep -F 'The managed store needs PostgreSQL 16+ with pgvector.' "$scratch/result"
grep -Fx 'https://github.com/halbritt/cairn/releases/latest/download/SHA256SUMS' "$scratch/requests"
reject_text 'Search by meaning is off'
test -x "$CAIRN_INSTALL_DIR/cairn"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = original
test "$(wc -l < "$scratch/stages")" -eq 1
rm "$scratch/stages"

make_archive upgrade
FIXTURE_MACHINE=aarch64 CAIRN_RELEASE_URL=https://release-fixture.invalid/ expect_success v0.1.0
grep -F 'The ARM64 release supports keyword search' "$scratch/result"
grep -Fx 'https://release-fixture.invalid/download/v0.1.0/cairn-linux-arm64.tar.gz' "$scratch/requests"
reject_text 'Search by meaning is off'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade

# Integrity failures refuse the install whether or not search by meaning can run.
make_archive corrupt
printf 'modified\n' >> "$scratch/assets/cairn-linux-amd64.tar.gz"
expect_failure 'checksum mismatch'
BWRAP_REFUSED=1 expect_failure 'checksum mismatch'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade
test ! -e "$scratch/stages"

# A failed self-test still installs Cairn with keyword search and a retry command.
make_archive unqualified
FAIL_QUALIFICATION=1 expect_success
expect_line 'Search by meaning is off. Keyword search works.'
expect_line "Reason: The worker's self-test or activation failed."
expect_line '  semantic package refused: fixture self-test failure'
expect_line 'See https://github.com/halbritt/cairn/blob/main/docs/install.md#if-search-by-meaning-is-off'
reject_text 'Search by meaning is active'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = unqualified
test "$(wc -l < "$scratch/stages")" -eq 1
test ! -e "$semantic_dir/active-embed.json"
retry=$(retry_command)
test "$retry" = "curl -fsSL https://github.com/halbritt/cairn/releases/latest/download/install.sh | CAIRN_INSTALL_DIR='$CAIRN_INSTALL_DIR' CAIRN_HOME=$CAIRN_HOME sh"

# The retry command works from another directory without the original environment.
rm "$scratch/requests"
run_retry "$retry"
expect_line 'Search by meaning is active for the next Cairn API start.'
grep -Fx 'https://github.com/halbritt/cairn/releases/latest/download/install.sh' "$scratch/requests"
grep -Fx "Installed Cairn binaries in $CAIRN_INSTALL_DIR" "$scratch/result"
test "$(wc -l < "$scratch/stages")" -eq 2

# A pinned release keeps its version and release root in the retry command.
rm "$scratch/requests"
FAIL_QUALIFICATION=1 CAIRN_RELEASE_URL=https://release-fixture.invalid/ expect_success v0.1.0
retry=$(retry_command)
test "$retry" = "curl -fsSL https://release-fixture.invalid/download/v0.1.0/install.sh | CAIRN_RELEASE_URL=https://release-fixture.invalid CAIRN_INSTALL_DIR='$CAIRN_INSTALL_DIR' CAIRN_HOME=$CAIRN_HOME sh -s -- v0.1.0"
rm "$scratch/requests"
run_retry "$retry"
expect_line 'Search by meaning is active for the next Cairn API start.'
grep -Fx 'https://release-fixture.invalid/download/v0.1.0/install.sh' "$scratch/requests"
grep -Fx 'https://release-fixture.invalid/download/v0.1.0/cairn-linux-amd64.tar.gz' "$scratch/requests"

# Missing prerequisites install keyword search without running the self-test.
rm "$scratch/stages"
make_archive sandboxless
BWRAP_REFUSED=1 expect_success
expect_line 'Search by meaning is off. Keyword search works.'
expect_line "Reason: Bubblewrap could not start the unprivileged sandbox that the worker's self-test needs."
expect_line '  bwrap: setting up uid map: Permission denied'
grep -F 'scoped AppArmor profile' "$scratch/result"
grep -F 'docs/install.md#if-search-by-meaning-is-off' "$scratch/result"
test -n "$(retry_command)"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = sandboxless
test ! -e "$scratch/stages"

make_archive as-root
FIXTURE_UID=0 expect_success
expect_line 'Reason: The installer ran as root.'
expect_line 'Run the installer as your regular user.'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = as-root

make_archive old-python
FIXTURE_OLD_PYTHON=1 expect_success
expect_line 'Reason: Search by meaning needs Python 3.11 or newer; python3 is Python 3.10.12.'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = old-python
test ! -e "$scratch/stages"

make_archive binutils-free
PATH="$scratch/no-readelf" expect_success
expect_line 'Reason: The readelf command is missing.'
expect_line '  sudo apt-get update && sudo apt-get install python3 binutils bubblewrap'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = binutils-free
test ! -e "$scratch/stages"

# An upgrade that cannot set up its worker keeps the worker that was already active.
make_selection
make_archive kept
FAIL_QUALIFICATION=1 expect_success
expect_line 'Search by meaning keeps the worker that was already active.'
expect_line 'The worker from this release was not set up.'
expect_line "Reason: The worker's self-test or activation failed."
expect_line '  https://github.com/halbritt/cairn/blob/main/docs/install.md#check-search-by-meaning'
expect_line 'To set up the worker from this release, fix the problem and run the installer again:'
reject_text 'Search by meaning is off'
sha256sum --check --strict --quiet "$scratch/selection"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = kept

make_archive kept-sandboxless
BWRAP_REFUSED=1 expect_success
expect_line 'Search by meaning keeps the worker that was already active.'
sha256sum --check --strict --quiet "$scratch/selection"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = kept-sandboxless

# An active worker whose selection cannot be verified stops the install.
printf '{}\n' > "$semantic_dir/active-embed.json"
make_archive unverified
expect_failure 'cannot verify the existing semantic selection'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = kept-sandboxless
rm "$semantic_dir/active-embed.json" "$semantic_dir/active-selection.json"

make_archive duplicate
cat "$scratch/assets/SHA256SUMS" "$scratch/assets/SHA256SUMS" > "$scratch/duplicate"
mv "$scratch/duplicate" "$scratch/assets/SHA256SUMS"
expect_failure 'missing or ambiguous checksum'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = kept-sandboxless

rm "$scratch/requests"
FIXTURE_MACHINE=riscv64 expect_failure 'unsupported architecture'
CAIRN_RELEASE_URL=http://release-fixture.invalid expect_failure 'must be an HTTPS release root'
NETWORK_FAILURE=1 expect_failure 'could not download checksums'
test ! -e "$scratch/requests"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = kept-sandboxless

make_archive occupied
rm "$CAIRN_INSTALL_DIR/cairn-lifecycle"
mkdir "$CAIRN_INSTALL_DIR/cairn-lifecycle"
expect_failure 'destination is a directory'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = kept-sandboxless

printf '%s\n' 'Installer checks passed.'
