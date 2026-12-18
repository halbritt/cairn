#!/bin/sh
# Parse the whole installer before running it, including when reading from curl.
{
    set -eu

    fail() {
        printf 'cairn install: %s\n' "$*" >&2
        exit 1
    }

    download() {
        # Allow slow links to finish the model archive, but stop stalled transfers.
        curl -q --proto '=https' --proto-redir '=https' --fail --silent \
            --show-error --location --connect-timeout 15 --speed-limit 1024 --speed-time 60 \
            --output "$2" "$1"
    }

    check_postgres_bin() {
        [ -x "$1/pg_ctl" ] || return 1
        major=$("$1/pg_ctl" --version 2>/dev/null | awk '$2 == "(PostgreSQL)" {split($3, v, "."); print v[1]}')
        case "$major" in
            ''|*[!0-9]*) return 1 ;;
        esac
        [ "$major" -ge 16 ] || return 1
        sharedir=$("$1/pg_config" --sharedir 2>/dev/null) || return 1
        [ -r "$sharedir/extension/vector.control" ]
    }

    check_postgres() {
        if [ -n "${CAIRN_PG_BIN:-}" ]; then
            check_postgres_bin "$CAIRN_PG_BIN"
            return
        fi
        for pg_bin in /usr/lib/postgresql/*/bin; do
            check_postgres_bin "$pg_bin" && return 0
        done
        pg_bin=$(pg_config --bindir 2>/dev/null) || return 1
        check_postgres_bin "$pg_bin"
    }

    postgres_help() {
        printf '\nThe managed store needs PostgreSQL 16+ with pgvector.\n'
        if [ -n "${CAIRN_PG_BIN:-}" ]; then
            printf 'Set CAIRN_PG_BIN to compatible PostgreSQL tools, or unset it to use auto-detection.\n'
        fi
        os=$(awk -F= '
            $1 == "ID" { gsub(/"/, "", $2); id = $2 }
            $1 == "VERSION_ID" { gsub(/"/, "", $2); version = $2 }
            END { print id ":" version }
        ' /etc/os-release 2>/dev/null || :)
        # Ubuntu base images may have no apt package indexes yet.
        case "$os" in
            ubuntu:24.04) pg_major=16 ;;
            ubuntu:26.04) pg_major=18 ;;
            *) pg_major=$(apt-cache depends postgresql 2>/dev/null |
                 awk '/Depends: postgresql-[0-9]+$/ {sub(/^postgresql-/, "", $2); print $2; exit}') ;;
        esac
        case "$pg_major" in
            ''|*[!0-9]*) pg_major=16 ;;
            *) [ "$pg_major" -ge 16 ] || pg_major=16 ;;
        esac
        if command -v apt-get >/dev/null 2>&1; then
            printf 'With an apt repository offering these packages, run as an administrator:\n'
            printf '  sudo apt-get update && sudo apt-get install postgresql-%s postgresql-%s-pgvector\n' "$pg_major" "$pg_major"
        fi
    }

    # Search by meaning is optional. A missing prerequisite or a failed worker
    # self-test leaves Cairn with keyword search; semantic_off records why so the
    # installer can say so at the end. Integrity failures, the binary destination
    # and an unverifiable active selection still stop the installer with fail.
    semantic_off() {
        semantic_reason=$1
        shift
        : > "$scratch/semantic-help"
        [ "$#" -eq 0 ] || printf '%s\n' "$@" > "$scratch/semantic-help"
        return 1
    }

    # An active worker must match its selection record before the installer
    # reports on it or stages another, whether or not search by meaning can run.
    verify_active_selection() {
        if [ ! -e "$semantic_dir/active-embed.json" ] && [ ! -L "$semantic_dir/active-embed.json" ]; then
            return 0
        fi
        command -v python3 >/dev/null 2>&1 ||
            fail 'cannot verify the existing semantic selection without python3; keep the existing install and inspect CAIRN_HOME/semantic-rust'
        python3 -I -B -c '
import hashlib, json, pathlib, re, sys
root = pathlib.Path(sys.argv[1])
selection = root / "active-selection.json"
active = root / "active-embed.json"
if selection.is_symlink() or not selection.is_file() or active.is_symlink() or not active.is_file():
    sys.exit("active semantic configuration has no regular selection record")
record = json.loads(selection.read_text())
model = record.get("embed_model_sha256")
if not isinstance(model, str) or not re.fullmatch(r"[0-9a-f]{64}", model):
    sys.exit("active semantic configuration has no recorded model identity")
if hashlib.sha256(active.read_bytes()).hexdigest() != record.get("embed_config", {}).get("sha256"):
    sys.exit("active semantic configuration differs from its selection record")
' "$semantic_dir" ||
            fail 'cannot verify the existing semantic selection; keep the existing install and inspect CAIRN_HOME/semantic-rust'
        semantic_active=1
    }

    # Serialize installers even if they use different binary destinations.
    lock_semantic_dir() {
        if ! { command exec 8< "$semantic_dir"; } 2> "$scratch/semantic-detail"; then
            semantic_off "Cannot open $semantic_dir."
            return
        fi
        flock -x -w 30 8 || fail "another install is using $semantic_dir"
        semantic_locked=1
        verify_active_selection
    }

    # Name each selection file by content so a failed run can tell whether it
    # changed the selected worker.
    selection_fingerprint() {
        for name in active-embed.json active-selection.json; do
            if [ -L "$semantic_dir/$name" ]; then
                printf '%s link\n' "$name"
            elif [ -f "$semantic_dir/$name" ]; then
                printf '%s %s\n' "$name" "$(sha256sum < "$semantic_dir/$name" 2>&1)"
            elif [ -e "$semantic_dir/$name" ]; then
                printf '%s other\n' "$name"
            else
                printf '%s absent\n' "$name"
            fi
        done
    }

    check_semantic_runtime() {
        if [ "$(id -u)" -eq 0 ]; then
            semantic_off 'The installer ran as root.' \
                'Run the installer as your regular user.'
            return
        fi
        for tool in python3 readelf bwrap readlink; do
            if ! command -v "$tool" >/dev/null 2>&1; then
                semantic_off "The $tool command is missing." \
                    'Search by meaning needs Python 3, binutils and bubblewrap. On apt systems, an administrator can run:' \
                    '  sudo apt-get update && sudo apt-get install python3 binutils bubblewrap'
                return
            fi
        done
        if ! python3 -I -B -c 'import sys; sys.exit(sys.version_info < (3, 11))' >/dev/null 2>&1; then
            semantic_off "Search by meaning needs Python 3.11 or newer; python3 is $(python3 -V 2>&1 || :)." \
                'Install Python 3.11 or newer as python3.'
            return
        fi

        set -- --unshare-all --die-with-parent --new-session --clearenv --ro-bind /usr /usr
        for dir in /bin /lib /lib64 /sbin; do
            if [ -L "$dir" ]; then
                set -- "$@" --symlink "$(readlink "$dir")" "$dir"
            elif [ -d "$dir" ]; then
                set -- "$@" --ro-bind "$dir" "$dir"
            fi
        done
        if ! bwrap "$@" --proc /proc --remount-ro / -- /usr/bin/true > "$scratch/semantic-detail" 2>&1; then
            semantic_off "Bubblewrap could not start the unprivileged sandbox that the worker's self-test needs." \
                'On Ubuntu 24.04 and later, ask an administrator to allow user namespaces for /usr/bin/bwrap in a scoped AppArmor profile.' \
                'If running inside a container, check that its runtime policy permits the required namespaces and mounts.'
            return
        fi
    }

    # Take the worker directory lock before the binary destination lock, as an
    # install that starts with an existing directory does.
    prepare_semantic_dir() {
        [ -z "$semantic_locked" ] || return 0
        if ! (umask 077; mkdir -p -- "$semantic_dir") 2> "$scratch/semantic-detail"; then
            semantic_off "Cannot create $semantic_dir."
            return
        fi
        lock_semantic_dir
    }

    stage_semantic() {
        # Activation is the last step of this command. Exit status 3 is an
        # integrity failure and 4 an identity change; see docs/semantic-package.md.
        bundle=$scratch/semantic
        selection_before=$(selection_fingerprint)
        printf 'Qualifying search by meaning. This can take several minutes.\n'
        status=0
        python3 -I -B "$bundle/scripts/semantic_package.py" stage \
            --destination "$semantic_dir" --source-root "$bundle" \
            --build "$bundle/build" --model-dir "$bundle/model" \
            --ort "$bundle/native/ort" --openblas "$bundle/native/openblas" \
            --gfortran "$bundle/native/gfortran" --quadmath "$bundle/native/quadmath" \
            --provenance "$bundle/provenance.json" --scratch-root "$scratch" \
            --qualify --activate > "$scratch/semantic-result.json" 2> "$scratch/semantic-detail" || status=$?
        [ "$status" -ne 0 ] || return 0
        if [ "$(selection_fingerprint)" != "$selection_before" ]; then
            semantic_changed=1
        fi
        case "$status" in
            3)
                cat "$scratch/semantic-detail" >&2
                fail "search-by-meaning integrity check failed; no binaries were changed. See $docs#when-the-installer-stops" ;;
            4)
                semantic_retry=
                semantic_off 'The worker from this release has a different model identity than the one recorded for your index.' \
                    'Running the installer again does not change this. To move to the new identity and rebuild the index, follow:' \
                    "  $source_docs/semantic-package.md#staging" ;;
            *)
                semantic_off "The worker's self-test or activation failed." ;;
        esac
    }

    # Print a value as one shell word, quoting it only when needed. The
    # replacement has no backslash, so every awk gives the same result.
    shell_word() {
        case "$1" in
            ''|*[!A-Za-z0-9_./:=@%+,-]*)
                word=$1 awk 'BEGIN { s = ENVIRON["word"]; gsub(/\047/, "\047\"\047\"\047", s); printf "\047%s\047", s }' ;;
            *) printf '%s' "$1" ;;
        esac
    }

    # Rerun the same release with the same destinations from any directory.
    retry_command() {
        if [ "$version" = latest ]; then
            set -- "$releases/latest/download/install.sh"
        else
            set -- "$releases/download/$version/install.sh" " -s -- $version"
        fi
        printf 'curl -fsSL %s | ' "$(shell_word "$1")"
        if [ -n "${CAIRN_RELEASE_URL:-}" ]; then
            printf 'CAIRN_RELEASE_URL=%s ' "$(shell_word "$releases")"
        fi
        if [ -n "${CAIRN_INSTALL_DIR:-}" ]; then
            printf 'CAIRN_INSTALL_DIR=%s ' "$(shell_word "$dest")"
        fi
        if [ -n "${CAIRN_HOME:-}" ]; then
            printf 'CAIRN_HOME=%s ' "$(shell_word "$state")"
        fi
        printf 'sh%s\n' "${2:-}"
    }

    semantic_notice() {
        if [ -n "$semantic_changed" ]; then
            printf '\nThe search-by-meaning worker selection changed, but its activation reported an error.\n'
        elif [ -n "$semantic_active" ]; then
            printf '\nSearch by meaning keeps the worker that was already active.\n'
            printf 'The worker from this release was not set up.\n'
        else
            printf '\nSearch by meaning is off. Keyword search works.\n'
        fi
        printf 'Reason: %s\n' "$semantic_reason"
        awk '{ line[NR % 20] = $0 }
            END {
                start = NR > 20 ? NR - 19 : 1
                for (i = start; i <= NR; i++) print "  " substr(line[i % 20], 1, 400)
            }' "$scratch/semantic-detail"
        cat "$scratch/semantic-help"
        if [ -n "$semantic_changed" ] || [ -n "$semantic_active" ]; then
            printf 'After you restart the API, check search by meaning:\n  %s\n' "$docs#check-search-by-meaning"
        fi
        if [ -n "$semantic_retry" ]; then
            if [ -n "$semantic_active" ]; then
                printf 'To set up the worker from this release, fix the problem and run the installer again:\n'
            else
                printf 'To turn on search by meaning, fix the problem and run the installer again:\n'
            fi
            printf '  %s\n' "$(retry_command)"
        fi
        printf 'See %s\n' "$docs#if-search-by-meaning-is-off"
    }

    source_docs=https://github.com/halbritt/cairn/blob/main/docs
    docs=$source_docs/install.md

    # Move existing plugin installations to the new cairn-lifecycle. Only
    # their records change: hooks, approval, settings and package files stay.
    # A failure leaves the installations on their previous generation, which
    # keeps working, so it is reported and does not fail the install.
    upgrade_plugins() {
        plugin_state=${CAIRN_HOME:-${HOME:?HOME is required}/.local/share/cairn}
        case "$plugin_state" in
            /*) ;;
            *) plugin_state=$PWD/$plugin_state ;;
        esac
        [ -d "$plugin_state/installations" ] || return 0
        if plugin_upgrade=$("$dest/cairn" plugin upgrade --summary 2>&1); then
            [ -z "$plugin_upgrade" ] || printf '%s\n' "$plugin_upgrade"
        else
            printf 'Cairn plugin installations were not all upgraded:\n%s\n' "$plugin_upgrade" >&2
            printf 'They keep their previous generation. Run cairn plugin status, then cairn plugin install HARNESS --home DIR for each one. See %s#plugin-installations\n' "$docs" >&2
        fi
    }

    main() {
        [ "$#" -le 1 ] || fail 'usage: install.sh [VERSION]'
        version=${1:-latest}
        releases=${CAIRN_RELEASE_URL:-https://github.com/halbritt/cairn/releases}
        releases=${releases%/}
        case "$releases" in
            https://?*) ;;
            *) fail 'CAIRN_RELEASE_URL must be an HTTPS release root' ;;
        esac
        case "$version" in
            latest) assets=$releases/latest/download ;;
            v[0-9]*)
                case "$version" in
                    *[!a-zA-Z0-9.+-]*) fail "invalid version: $version" ;;
                esac
                assets=$releases/download/$version ;;
            *) fail "invalid version: $version" ;;
        esac

        [ "$(uname -s)" = Linux ] || fail 'only Linux is supported'
        machine=$(uname -m)
        case "$machine" in
            x86_64|amd64) arch=amd64 ;;
            aarch64|arm64) arch=arm64 ;;
            *) fail "unsupported architecture: $machine" ;;
        esac

        for command in curl sha256sum tar mktemp awk install mv flock; do
            command -v "$command" >/dev/null 2>&1 || fail "missing command: $command"
        done

        archive=cairn-linux-$arch.tar.gz
        scratch=$(mktemp -d)
        staging=
        trap 'rm -rf -- "$scratch"; if [ -n "$staging" ]; then rm -rf -- "$staging"; fi' 0
        trap 'exit 1' HUP INT TERM

        # keyword: ARM64; pending: amd64 prerequisites passed; off: amd64 without
        # search by meaning from this release; active: the new worker is selected.
        semantic=keyword
        semantic_reason=
        semantic_active=
        semantic_changed=
        semantic_locked=
        semantic_retry=1
        if [ "$arch" = amd64 ]; then
            state=${CAIRN_HOME:-${HOME:?HOME is required}/.local/share/cairn}
            case "$state" in
                /*) ;;
                *) state=$PWD/$state ;;
            esac
            semantic_dir=$state/semantic-rust
            : > "$scratch/semantic-detail"
            semantic=off
            semantic_ready=1
            if [ -e "$semantic_dir" ] || [ -L "$semantic_dir" ]; then
                lock_semantic_dir || semantic_ready=
            fi
            if [ -n "$semantic_ready" ] && check_semantic_runtime && prepare_semantic_dir; then
                semantic=pending
            fi
        fi
        download "$assets/SHA256SUMS" "$scratch/SHA256SUMS" || fail "could not download checksums for $version"
        if ! awk -v name="$archive" '
            NF == 2 && ($2 == name || $2 == "*" name) &&
                length($1) == 64 && $1 ~ /^[a-fA-F0-9]+$/ { print $1 "  " name; matches++ }
            END { if (matches != 1) exit 1 }
        ' "$scratch/SHA256SUMS" > "$scratch/checksum"; then
            fail "missing or ambiguous checksum for $archive"
        fi
        download "$assets/$archive" "$scratch/$archive" || fail "could not download $archive for $version"
        (cd "$scratch" && sha256sum --check --strict --status checksum) || fail "checksum mismatch for $archive"

        set -- cairn cairn-lifecycle cairn-stage-lifecycle cairn-codex-launch cairn-campaign-launch cairn-term-launch
        semantic_member=
        [ "$semantic" != pending ] || semantic_member=semantic
        tar -xzf "$scratch/$archive" -C "$scratch" --no-same-owner --no-same-permissions "$@" ${semantic_member:+"$semantic_member"} ||
            fail "could not unpack $archive"

        dest=${CAIRN_INSTALL_DIR:-${HOME:?HOME is required}/.local/bin}
        case "$dest" in
            /*) ;;
            *) dest=$PWD/$dest ;;
        esac
        mkdir -p -- "$dest" || fail "cannot create $dest"
        # Lock the directory inode so installs to the same destination cannot interleave.
        exec 9< "$dest"
        flock -x -w 30 9 || fail "another install is using $dest"
        staging=$(mktemp -d "$dest/.cairn-install.XXXXXXXX")
        for binary do
            if [ ! -s "$scratch/$binary" ] || [ ! -f "$scratch/$binary" ] || [ -L "$scratch/$binary" ]; then
                fail "invalid archive member: $binary"
            fi
            [ ! -d "$dest/$binary" ] || fail "destination is a directory: $dest/$binary"
            install -m 0755 -- "$scratch/$binary" "$staging/$binary" || fail "cannot stage $binary"
        done
        if [ "$semantic" = pending ]; then
            semantic=off
            if stage_semantic; then
                semantic=active
            fi
        fi
        # A verified selection record does not guarantee this release can
        # decode the retained worker configuration when the API starts.
        if [ "$semantic" = off ] && [ -n "$semantic_active" ] && [ -z "$semantic_changed" ]; then
            CAIRN_HOME="$state" "$staging/cairn" serve --check-semantic-rust-config ||
                fail "new cairn cannot read the active worker configuration; no binaries were changed. See $docs#when-the-installer-stops"
        fi
        for binary do
            mv -fT -- "$staging/$binary" "$dest/$binary" || fail "cannot replace $dest/$binary"
        done
        printf 'Installed Cairn binaries in %s\n' "$dest"
        upgrade_plugins
        case ":${PATH:-}:" in
            *":$dest:"*) ;;
            *) printf 'Add %s to PATH before running cairn.\n' "$dest" ;;
        esac
        case "$semantic" in
            active) printf 'Search by meaning is active for the next Cairn API start.\n' ;;
            keyword) printf 'The ARM64 release supports keyword search. Search by meaning is available in the amd64 release.\n' ;;
            *) semantic_notice ;;
        esac
        check_postgres || postgres_help
        printf '\nNext, run cairn store init as your regular user and follow:\n'
        printf '  https://github.com/halbritt/cairn#connect-your-agent\n'
    }

    main "$@"
}
