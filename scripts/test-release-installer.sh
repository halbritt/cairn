#!/bin/sh
# Exercise the shipped installer with deterministic release responses.
set -eu

cd "$(dirname "$0")/.."
installer=$PWD/install.sh
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' 0
trap 'exit 1' HUP INT TERM

mkdir "$scratch/bin" "$scratch/assets" "$scratch/payload"
mkdir -p "$scratch/payload/semantic/scripts"
export RELEASE_FIXTURE="$scratch"
export FIXTURE_PYTHON
FIXTURE_PYTHON=$(command -v python3)
export PATH="$scratch/bin:$PATH"
export CAIRN_INSTALL_DIR="$scratch/install dir"
export CAIRN_PG_BIN="$scratch/no-postgres"
export CAIRN_HOME="$scratch/cairn-home"
unset CAIRN_RELEASE_URL

cat > "$scratch/bin/curl" <<'CURL'
#!/bin/sh
set -eu
test "${NETWORK_FAILURE:-0}" = 0 || exit 7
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
cat > "$scratch/bin/python3" <<'PYTHON'
#!/bin/sh
case "$*" in
    *"semantic_package.py stage "*" --qualify --activate") ;;
    *) exec "$FIXTURE_PYTHON" "$@" ;;
esac
test "${FAIL_QUALIFICATION:-0}" = 0
PYTHON

cat > "$scratch/bin/bwrap" <<'BWRAP'
#!/bin/sh
case "$*" in
    *"--unshare-all "*"--ro-bind /usr /usr "*" --proc /proc "*" -- /usr/bin/true") ;;
    *) exit 2 ;;
esac
test "${BWRAP_REFUSED:-0}" = 0
BWRAP

cat > "$scratch/bin/readelf" <<'READELF'
#!/bin/sh
exit 0
READELF

chmod +x "$scratch/bin/"*

make_archive() {
    set -- "$1" cairn cairn-lifecycle cairn-stage-lifecycle cairn-codex-launch cairn-campaign-launch
    contents=$1
    shift
    for binary do
        printf '%s\n' "$contents" > "$scratch/payload/$binary"
    done
    tar -czf "$scratch/assets/cairn-linux-amd64.tar.gz" -C "$scratch/payload" "$@" semantic
    tar -czf "$scratch/assets/cairn-linux-arm64.tar.gz" -C "$scratch/payload" "$@"
    (
        cd "$scratch/assets"
        sha256sum cairn-linux-amd64.tar.gz cairn-linux-arm64.tar.gz > SHA256SUMS
    )
}

run() {
    sh "$installer" "$@" >"$scratch/result" 2>&1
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

make_archive original
run
grep -F 'Search by meaning is active' "$scratch/result"
grep -F "Add $CAIRN_INSTALL_DIR to PATH" "$scratch/result"
grep -F 'The managed store needs PostgreSQL 16+ with pgvector.' "$scratch/result"
grep -Fx 'https://github.com/halbritt/cairn/releases/latest/download/SHA256SUMS' "$scratch/requests"
test -x "$CAIRN_INSTALL_DIR/cairn"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = original

make_archive upgrade
FIXTURE_MACHINE=aarch64 CAIRN_RELEASE_URL=https://release-fixture.invalid/ run v0.1.0
grep -F 'The ARM64 release supports keyword search' "$scratch/result"
grep -Fx 'https://release-fixture.invalid/download/v0.1.0/cairn-linux-arm64.tar.gz' "$scratch/requests"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade

make_archive corrupt
printf 'modified\n' >> "$scratch/assets/cairn-linux-amd64.tar.gz"
expect_failure 'checksum mismatch'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade

make_archive unqualified
FAIL_QUALIFICATION=1 expect_failure 'could not qualify and activate search by meaning'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade

printf '{}\n' > "$CAIRN_HOME/semantic-rust/active-embed.json"
expect_failure 'cannot verify the existing semantic selection'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade
rm "$CAIRN_HOME/semantic-rust/active-embed.json"

make_archive duplicate
cat "$scratch/assets/SHA256SUMS" "$scratch/assets/SHA256SUMS" > "$scratch/duplicate"
mv "$scratch/duplicate" "$scratch/assets/SHA256SUMS"
expect_failure 'missing or ambiguous checksum'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade

rm "$scratch/requests"
FIXTURE_MACHINE=riscv64 expect_failure 'unsupported architecture'
BWRAP_REFUSED=1 expect_failure 'bubblewrap could not start the unprivileged sandbox'
grep -F 'scoped AppArmor profile' "$scratch/result"
grep -F 'docs/install.md#prerequisites' "$scratch/result"
CAIRN_RELEASE_URL=http://release-fixture.invalid expect_failure 'must be an HTTPS release root'
NETWORK_FAILURE=1 expect_failure 'could not download checksums'
test ! -e "$scratch/requests"
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade

make_archive occupied
rm "$CAIRN_INSTALL_DIR/cairn-lifecycle"
mkdir "$CAIRN_INSTALL_DIR/cairn-lifecycle"
expect_failure 'destination is a directory'
test "$(cat "$CAIRN_INSTALL_DIR/cairn")" = upgrade

printf '%s\n' 'Installer checks passed.'
