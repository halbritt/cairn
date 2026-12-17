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

    check_semantic_runtime() {
        for tool in python3 readelf bwrap readlink; do
            command -v "$tool" >/dev/null 2>&1 ||
                fail 'search by meaning requires Python 3, binutils and bubblewrap. Run: sudo apt-get update && sudo apt-get install python3 binutils bubblewrap'
        done
        [ "$(id -u)" -ne 0 ] || fail 'run the amd64 installer as your regular user'

        set -- --unshare-all --die-with-parent --new-session --clearenv --ro-bind /usr /usr
        for dir in /bin /lib /lib64 /sbin; do
            if [ -L "$dir" ]; then
                set -- "$@" --symlink "$(readlink "$dir")" "$dir"
            elif [ -d "$dir" ]; then
                set -- "$@" --ro-bind "$dir" "$dir"
            fi
        done
        if ! bwrap "$@" --proc /proc --remount-ro / -- /usr/bin/true; then
            printf '%s\n' \
                'On Ubuntu 24.04 and later, ask an administrator to allow user namespaces for /usr/bin/bwrap in a scoped AppArmor profile.' \
                'If running inside a container, check that its runtime policy permits the required namespaces and mounts.' \
                'See https://github.com/halbritt/cairn/blob/main/docs/install.md#prerequisites' >&2
            fail 'bubblewrap could not start the unprivileged sandbox required to qualify search by meaning'
        fi
    }

    stage_semantic() {
        state=${CAIRN_HOME:-${HOME:?HOME is required}/.local/share/cairn}
        case "$state" in
            /*) ;;
            *) state=$PWD/$state ;;
        esac
        semantic_dir=$state/semantic-rust
        (umask 077; mkdir -p -- "$semantic_dir") || fail "cannot create $semantic_dir"

        # Serialize installers even if they use different binary destinations.
        exec 8< "$semantic_dir"
        flock -x -w 30 8 || fail "another install is using $semantic_dir"
        if [ -e "$semantic_dir/active-embed.json" ] || [ -L "$semantic_dir/active-embed.json" ]; then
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
        fi

        bundle=$scratch/semantic
        printf 'Qualifying search by meaning. This can take several minutes.\n'
        python3 -I -B "$bundle/scripts/semantic_package.py" stage \
            --destination "$semantic_dir" --source-root "$bundle" \
            --build "$bundle/build" --model-dir "$bundle/model" \
            --ort "$bundle/native/ort" --openblas "$bundle/native/openblas" \
            --gfortran "$bundle/native/gfortran" --quadmath "$bundle/native/quadmath" \
            --provenance "$bundle/provenance.json" --scratch-root "$scratch" \
            --qualify --activate > "$scratch/semantic-result.json" ||
            fail 'could not qualify and activate search by meaning; see the staging error above'
        printf 'Search by meaning is active for the next Cairn API start.\n'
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

        if [ "$arch" = amd64 ]; then
            check_semantic_runtime
        fi
        archive=cairn-linux-$arch.tar.gz
        scratch=$(mktemp -d)
        staging=
        trap 'rm -rf -- "$scratch"; if [ -n "$staging" ]; then rm -rf -- "$staging"; fi' 0
        trap 'exit 1' HUP INT TERM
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

        set -- cairn cairn-lifecycle cairn-stage-lifecycle cairn-codex-launch cairn-campaign-launch
        semantic_member=
        [ "$arch" != amd64 ] || semantic_member=semantic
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
        if [ "$arch" = amd64 ]; then
            stage_semantic
        else
            printf 'The ARM64 release supports keyword search. Search by meaning is available in the amd64 release.\n'
        fi
        for binary do
            mv -fT -- "$staging/$binary" "$dest/$binary" || fail "cannot replace $dest/$binary"
        done
        printf 'Installed Cairn binaries in %s\n' "$dest"
        case ":${PATH:-}:" in
            *":$dest:"*) ;;
            *) printf 'Add %s to PATH before running cairn.\n' "$dest" ;;
        esac
        check_postgres || postgres_help
        printf '\nNext, run cairn store init as your regular user and follow:\n'
        printf '  https://github.com/halbritt/cairn#connect-your-agent\n'
    }

    main "$@"
}
