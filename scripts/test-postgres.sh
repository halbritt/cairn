#!/usr/bin/env bash
# Start only a disposable cluster owned by this invocation. No shared DB touched.
#
# Places the active disposable run root (PGDATA, builds, artifacts, logs) on
# the selected filesystem: CAIRN_TEST_TMPDIR, then $XDG_CACHE_HOME/cairn/test-runs,
# then $HOME/.cache/cairn/test-runs. Caches an initialized PGDATA template under
# $CAIRN_PGDATA_CACHE_DIR (default ${XDG_CACHE_HOME:-$HOME/.cache}/cairn/pgdata-cache;
# disable with CAIRN_PGDATA_CACHE=0). When the active root is long or contains
# whitespace, allocates a private owner-only short socket directory under
# /tmp/cairn-sock.* for PostgreSQL and fixture-owned Unix sockets, cleaned up
# strictly for this run. Migrates one template database (cairn_template),
# batches DB-free Go packages under -race, and runs isolated DB-consuming Go
# packages and Python fixtures bounded by CAIRN_TEST_JOBS.
#
# CAIRN_TEST_ONLY='<glob> ...' runs only the Python fixtures whose script stem
# matches one of the space-separated globs (for example
# CAIRN_TEST_ONLY='check_inbox_resume_disposable') and skips the Go package
# suites; use it while developing fixtures.
set -euo pipefail
cd "$(dirname "$0")/.."
only="${CAIRN_TEST_ONLY:-}"
go_package=""
go_pattern="."
if [[ "${1:-}" == "--go" ]]; then
    shift
    if [[ "$#" -lt 1 || "$#" -gt 2 || -n "$only" ]]; then
        echo "usage: test-postgres.sh --go ONE_PACKAGE [TEST_REGEX] (without CAIRN_TEST_ONLY)" >&2
        exit 2
    fi
    go_package="$1"
    go_pattern="${2:-.}"
elif [[ "$#" -ne 0 ]]; then
    echo "unsupported test-postgres.sh arguments" >&2
    exit 2
fi
default_jobs() {
    local cpus
    cpus="$(nproc 2>/dev/null || echo 4)"
    if (( cpus > 4 )); then
        echo 4
    elif (( cpus < 2 )); then
        echo 2
    else
        echo "$cpus"
    fi
}
jobs="${CAIRN_TEST_JOBS:-$(default_jobs)}"
if [[ ! "$jobs" =~ ^[1-9][0-9]*$ ]]; then
    echo "CAIRN_TEST_JOBS must be a positive integer (got: $jobs)" >&2
    exit 2
fi
host_cpus="$(nproc 2>/dev/null || echo 4)"
go_pkg_procs=$(( host_cpus / jobs ))
if (( go_pkg_procs < 2 )); then
    go_pkg_procs=2
elif (( go_pkg_procs > 4 )); then
    go_pkg_procs=4
fi
# Newest installed server with pgvector (scripts/pg-bin.sh); CAIRN_PG_BIN
# still overrides the choice and is exported.
source "$(dirname "$0")/pg-bin.sh"
pg_bin="${CAIRN_PG_BIN:-$(cairn_pg_bin)}"
# Fixtures that start their own clusters (scripts/disposable_host.py) use the same server.
export CAIRN_PG_BIN="$pg_bin"
resolve_test_base() {
    if [[ -n "${CAIRN_TEST_TMPDIR:-}" ]]; then
        printf '%s\n' "$CAIRN_TEST_TMPDIR"
    elif [[ -n "${XDG_CACHE_HOME:-}" ]]; then
        printf '%s\n' "$XDG_CACHE_HOME/cairn/test-runs"
    else
        printf '%s\n' "$HOME/.cache/cairn/test-runs"
    fi
}
test_base="$(resolve_test_base)"
(umask 077; mkdir -p "$test_base")
if [[ -z "${CAIRN_TEST_TMPDIR:-}" ]]; then
    chmod 700 "$test_base"
fi
test_base="$(cd "$test_base" && pwd -P)"
test_root="$(mktemp -d "$test_base/cairn-postgres.XXXXXXXX")"
chmod 700 "$test_root"
mkdir -m 700 "$test_root/logs"
socket_root=""
pg_socket_dir="$test_root/socket"
test_root_bytes="$(LC_ALL=C printf '%s' "$test_root" | wc -c)"
if (( test_root_bytes > 40 )) || [[ "$test_root" =~ [[:space:]] ]]; then
    socket_root="$(mktemp -d /tmp/cairn-sock.XXXXXXXX)"
    chmod 700 "$socket_root"
    mkdir -m 700 "$socket_root/pg" "$socket_root/api"
    pg_socket_dir="$socket_root/pg"
    (umask 077; printf '%s\n' "$socket_root" > "$test_root/socket_root")
    chmod 600 "$test_root/socket_root"
    export CAIRN_DISPOSABLE_SOCKET_ROOT="$socket_root"
else
    mkdir -m 700 "$pg_socket_dir"
    unset CAIRN_DISPOSABLE_SOCKET_ROOT
fi
declare -A job_label=() job_log=() job_start=()
failed_jobs=()
job_seq=0
cleanup() {
    local check_status=$?
    trap - EXIT INT TERM
    set +e
    local pid
    for pid in "${!job_label[@]}"; do
        pkill -TERM -P "$pid" 2>/dev/null || true
        kill -TERM "$pid" 2>/dev/null || true
    done
    if (( ${#job_label[@]} > 0 )); then
        sleep 0.2
        for pid in "${!job_label[@]}"; do
            pkill -KILL -P "$pid" 2>/dev/null || true
            kill -KILL "$pid" 2>/dev/null || true
            wait "$pid" 2>/dev/null || true
        done
    fi
    if [[ -f "$test_root/data/postmaster.pid" ]]; then
        if ! "$pg_bin/pg_ctl" -D "$test_root/data" -m immediate -w stop >/dev/null; then
            echo "Could not stop the test database; artifacts retained at $test_root" >&2
            exit 1
        fi
        if "$pg_bin/pg_ctl" -D "$test_root/data" status >/dev/null 2>&1; then
            echo "Test database still running after stop; artifacts retained at $test_root" >&2
            exit 1
        fi
    fi
    if [[ -n "$socket_root" && -d "$socket_root" ]]; then
        rm -rf -- "$socket_root"
    fi
    if [[ "$check_status" -eq 0 ]]; then
        rm -rf -- "$test_root"
    else
        echo "Integration check failed (exit $check_status); artifacts retained at $test_root" >&2
    fi
    exit "$check_status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
prepare_pgdata() {
    if [[ "${CAIRN_PGDATA_CACHE:-1}" == "0" ]]; then
        "$pg_bin/initdb" -D "$test_root/data" --auth-local=trust --auth-host=reject --no-locale -E UTF8 >/dev/null
        return
    fi
    local cache_root pg_version cache_key cache_entry staging
    cache_root="${CAIRN_PGDATA_CACHE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/cairn/pgdata-cache}"
    pg_version="$("$pg_bin/postgres" --version)"
    cache_key="v1-$(printf '%s\n%s\n' "$pg_bin" "$pg_version" | sha256sum | cut -c1-16)"
    cache_entry="$cache_root/$cache_key"
    (umask 077; mkdir -p "$cache_root")
    chmod 700 "$cache_root"
    (
        umask 077
        flock -x 9
        if [[ ! -f "$cache_entry/PG_VERSION" || ! -f "$cache_entry/.ready" ]]; then
            staging="$(mktemp -d "$cache_root/.init.XXXXXXXX")"
            trap 'rm -rf -- "$staging"' ERR
            "$pg_bin/initdb" -D "$staging" --auth-local=trust --auth-host=reject --no-locale -E UTF8 >/dev/null
            chmod 700 "$staging"
            printf '%s\n' "$pg_version" > "$staging/.ready"
            rm -rf -- "$cache_entry"
            mv "$staging" "$cache_entry"
        fi
    ) 9>"$cache_root/$cache_key.lock"
    chmod 600 "$cache_root/$cache_key.lock" 2>/dev/null || true
    cp -a --reflink=auto "$cache_entry" "$test_root/data"
    rm -f -- "$test_root/data/.ready"
    chmod 700 "$test_root/data"
}
prepare_pgdata
"$pg_bin/pg_ctl" -D "$test_root/data" -l "$test_root/postgres.log" \
    -o "-F -k $pg_socket_dir -c listen_addresses='' -c max_connections=400 -c synchronous_commit=off -c full_page_writes=off -c checkpoint_timeout=30min" \
    -w start >/dev/null
if [[ -n "$go_package" ]]; then
    "$pg_bin/createdb" -h "$pg_socket_dir" cairn_test
    go list "$go_package" > "$test_root/packages"
    if [[ "$(wc -l < "$test_root/packages")" -ne 1 ]]; then
        echo "focused store check requires exactly one Go package" >&2
        exit 2
    fi
    test_dsn="host=$pg_socket_dir dbname=cairn_test sslmode=disable"
    CAIRN_TEST_DATABASE_URL="$test_dsn" CAIRN_DATABASE_URL="$test_dsn" \
        go test -race -count=1 -timeout=15m -run "$go_pattern" "$go_package"
    exit
fi
go build -o "$test_root/cairn" ./cmd/cairn
go build -o "$test_root/cairn-lifecycle" ./cmd/cairn-lifecycle
go build -o "$test_root/cairn-stage-lifecycle" ./cmd/cairn-stage-lifecycle
"$pg_bin/createdb" -h "$pg_socket_dir" cairn_template
CAIRN_DATABASE_URL="host=$pg_socket_dir dbname=cairn_template sslmode=disable" \
    "$test_root/cairn" migrate
"$pg_bin/psql" -h "$pg_socket_dir" -d postgres -X -v ON_ERROR_STOP=1 \
    -c "ALTER DATABASE cairn_template IS_TEMPLATE = true" >/dev/null
printf '%s\n' "cairn_template" > "$test_root/template_db"
chmod 600 "$test_root/template_db"
clone_template_db() {
    local dbname="$1"
    (
        flock -x 9
        "$pg_bin/createdb" -h "$pg_socket_dir" -T cairn_template "$dbname"
    ) 9>"$test_root/template.lock"
}
reap_one_job() {
    local done_pid="" status=0 label log_file elapsed
    set +e
    wait -n -p done_pid "${!job_label[@]}"
    status=$?
    set -e
    label="${job_label[$done_pid]}"
    log_file="${job_log[$done_pid]}"
    elapsed=$((SECONDS - job_start[$done_pid]))
    unset 'job_label[$done_pid]' 'job_log[$done_pid]' 'job_start[$done_pid]'
    if [[ "$status" -eq 0 ]]; then
        printf 'PASS %s (%ss)\n' "$label" "$elapsed"
    else
        printf 'FAIL %s (exit %s, %ss) log=%s\n' "$label" "$status" "$elapsed" "$log_file" >&2
        cat "$log_file" >&2
        failed_jobs+=("$label (exit $status)")
    fi
}
spawn_job() {
    local label="$1"
    shift
    while (( ${#job_label[@]} >= jobs )); do
        reap_one_job
    done
    job_seq=$((job_seq + 1))
    local slug log_file pid
    slug="$(printf '%s' "$label" | tr -cs 'A-Za-z0-9._-' '_')"
    log_file="$test_root/logs/$(printf '%03d-%s.log' "$job_seq" "$slug")"
    "$@" >"$log_file" 2>&1 &
    pid=$!
    job_label[$pid]="$label"
    job_log[$pid]="$log_file"
    job_start[$pid]=$SECONDS
}
drain_jobs() {
    while (( ${#job_label[@]} > 0 )); do
        reap_one_job
    done
    if (( ${#failed_jobs[@]} > 0 )); then
        printf 'Failed integration jobs (%d):\n' "${#failed_jobs[@]}" >&2
        printf '  - %s\n' "${failed_jobs[@]}" >&2
        return 1
    fi
}
if [[ -z "$only" ]]; then
    # Batch DB-free Go packages in one race-enabled invocation, and isolate
    # DB-consuming packages onto cloned template databases bounded by CAIRN_TEST_JOBS.
    go list -f '{{.ImportPath}}	{{.Dir}}' ./... > "$test_root/packages"
    db_free_packages=()
    db_packages=()
    while IFS=$'\t' read -r test_package pkg_dir; do
        if compgen -G "$pkg_dir/*_test.go" >/dev/null && \
            grep -Eq 'CAIRN_TEST_DATABASE_URL|pgxpool\.|pgx\.Connect|core\.Open\(' "$pkg_dir"/*_test.go; then
            db_packages+=("$test_package")
        else
            db_free_packages+=("$test_package")
        fi
    done < "$test_root/packages"
    if (( ${#db_free_packages[@]} > 0 )); then
        db_free_home="$test_root/db-free-home"
        mkdir -m 700 "$db_free_home"
        db_free_start=$SECONDS
        CAIRN_HOME="$db_free_home" CAIRN_TEST_DATABASE_URL="" \
            CAIRN_DATABASE_URL="host=/nonexistent-db-free-batch dbname=denied" \
            go test -race -count=1 -p "$jobs" -timeout=30m "${db_free_packages[@]}"
        printf 'PASS go-db-free-batch (%d packages, %ss)\n' "${#db_free_packages[@]}" "$((SECONDS - db_free_start))"
    fi
    # Start the heaviest DB packages first to reduce tail wall-clock time.
    priority_order=(
        "github.com/halbritt/cairn/internal/apicontract"
        "github.com/halbritt/cairn/internal/lifecycle/coordination"
        "github.com/halbritt/cairn/core"
        "github.com/halbritt/cairn/localapi"
        "github.com/halbritt/cairn/cmd/cairn"
    )
    ordered_db_packages=()
    declare -A queued_pkg=()
    for prio in "${priority_order[@]}"; do
        for pkg in "${db_packages[@]}"; do
            if [[ "$pkg" == "$prio" ]]; then
                ordered_db_packages+=("$pkg")
                queued_pkg[$pkg]=1
            fi
        done
    done
    for pkg in "${db_packages[@]}"; do
        if [[ -z "${queued_pkg[$pkg]:-}" ]]; then
            ordered_db_packages+=("$pkg")
        fi
    done
    run_go_db_pkg() {
        local pkg="$1" db_name="$2" home_dir="$3" dsn
        mkdir -m 700 "$home_dir"
        clone_template_db "$db_name"
        dsn="host=$pg_socket_dir dbname=$db_name sslmode=disable"
        GOMAXPROCS="$go_pkg_procs" CAIRN_HOME="$home_dir" \
            CAIRN_TEST_DATABASE_URL="$dsn" CAIRN_DATABASE_URL="$dsn" \
            go test -race -count=1 -timeout=30m "$pkg"
    }
    test_db_number=0
    for test_package in "${ordered_db_packages[@]}"; do
        test_db_number=$((test_db_number + 1))
        spawn_job "go:${test_package#github.com/halbritt/cairn/}" \
            run_go_db_pkg "$test_package" "cairn_package_$test_db_number" "$test_root/pkg-home-$test_db_number"
    done
fi
clone_template_db cairn_test
export CAIRN_TEST_DATABASE_URL="host=$pg_socket_dir dbname=cairn_test sslmode=disable"
export CAIRN_DATABASE_URL="$CAIRN_TEST_DATABASE_URL"
"$test_root/cairn" create < fixtures/note.json >/dev/null
selected() {
    [[ -z "$only" ]] && return 0
    local stem pattern
    stem="$(basename "$1" .py)"
    for pattern in $only; do
        [[ "$stem" == $pattern ]] && return 0
    done
    return 1
}
# A disposable fixture receives the cluster root and the built binary; it owns
# its database (cloned from cairn_template via disposable_host.py), home,
# identities and API.
run_disposable() {
    local script="$1"
    shift
    CAIRN_DISPOSABLE_TEST_ROOT="$test_root" python3 -B "$script" "$test_root/cairn" "$@"
}
disposable() {
    local script="$1"
    shift
    selected "$script" || return 0
    local label="$(basename "$script" .py)"
    if [[ "$#" -gt 0 && "$1" != --* && "$1" != /* ]]; then
        label="${label}:$1"
    fi
    spawn_job "py:$label" run_disposable "$script" "$@"
}
# A shared-style fixture receives an isolated database cloned from
# cairn_template and its own private CAIRN_HOME so fixtures can run in parallel.
shared_db_number=0
run_shared() {
    local db_name="$1" home_dir="$2" script="$3"
    shift 3
    mkdir -m 700 "$home_dir"
    clone_template_db "$db_name"
    local dsn="host=$pg_socket_dir dbname=$db_name sslmode=disable"
    CAIRN_HOME="$home_dir" CAIRN_TEST_DATABASE_URL="$dsn" CAIRN_DATABASE_URL="$dsn" \
        python3 -B "$script" "$@"
}
shared() {
    local script="$1"
    shift
    selected "$script" || return 0
    shared_db_number=$((shared_db_number + 1))
    spawn_job "py:$(basename "$script" .py)" \
        run_shared "cairn_shared_$shared_db_number" "$test_root/shared-home-$shared_db_number" "$script" "$@"
}
run_protocol_skew() {
    clone_template_db cairn_protocol_skew
    local dsn="host=$pg_socket_dir dbname=cairn_protocol_skew sslmode=disable"
    CAIRN_TEST_DATABASE_URL="$dsn" CAIRN_DATABASE_URL="$dsn" \
        python3 -B scripts/check_protocol_skew.py "$test_root/cairn" "$test_root/protocol-skew-home"
}
run_source_opening_skew() {
    # Keep an empty (unmigrated) database so the skew probe exercises full
    # cross-version seeding/migration against PRE, FEATURE, and HEAD builds.
    "$pg_bin/createdb" -h "$pg_socket_dir" cairn_source_opening_skew
    local dsn="host=$pg_socket_dir dbname=cairn_source_opening_skew sslmode=disable"
    CAIRN_TEST_DATABASE_URL="$dsn" CAIRN_DATABASE_URL="$dsn" \
        python3 -B scripts/check_source_opening_gate_skew.py
}
# Launch longest cross-version and restore fixtures first to reduce tail latency.
if selected scripts/check_protocol_skew.py; then
    spawn_job "py:check_protocol_skew" run_protocol_skew
fi
if selected scripts/check_source_opening_gate_skew.py; then
    spawn_job "py:check_source_opening_gate_skew" run_source_opening_skew
fi
disposable scripts/check_work_projection_restore.py --report-directory "$test_root/work-projection-restore"
disposable scripts/check_work_artifact_restore.py --report-directory "$test_root/work-artifact-restore"
disposable scripts/check_scoped_coordination_recipe.py --report-directory "$test_root/scoped-coordination-recipe"
disposable scripts/check_documentarian_release.py
disposable scripts/check_multi_machine.py "$test_root/multi-machine-home"
disposable scripts/check_native_notice_batch.py
disposable scripts/check_notice_watcher_eligibility.py
disposable scripts/check_bound_compact_notice.py
disposable scripts/check_inbox_resume_disposable.py
disposable scripts/check_mcp_group_reply.py
disposable scripts/check_harness_hooks.py
disposable scripts/check_capture_background.py
disposable scripts/check_capture_background_native.py
disposable scripts/check_installation_hooks.py
# A selected native check requires a real client and fails if it is missing.
if [[ -n "$only" || "${CAIRN_TEST_PLUGIN_CLIENTS:-}" == 1 ]]; then
    disposable scripts/check_hermes_installer_native.py
    disposable scripts/check_plugin_clients.py
fi
# Body capture also requires OpenCode 2. Select this fixture explicitly.
if [[ -n "$only" ]]; then
    disposable scripts/check_plugin_body_capture.py
fi
shared scripts/check_agent_events.py "$test_root/cairn" "$test_root/event-home"
shared scripts/check_delivery_health.py "$test_root/cairn" "$test_root/delivery-health-home"
shared scripts/check_native_cancel.py "$test_root/cairn" "$test_root/native-cancel-home"
if [[ -n "${XDG_RUNTIME_DIR:-}" ]] && systemctl --user show-environment >/dev/null 2>&1; then
    shared scripts/check_wakeups.py "$test_root/cairn" "$test_root/wake-home"
    shared scripts/check_worker_pools.py "$test_root/cairn" "$test_root/pool-home"
    shared scripts/check_request_controls.py "$test_root/cairn" "$test_root/control-home"
else
    echo 'Wakeup process probe requires a systemd user manager; store wake tests still ran.' >&2
fi
shared scripts/check_use_report.py "$test_root/cairn"
shared scripts/check_run_resource_report.py "$test_root/cairn"
shared scripts/check_recall_observation.py "$test_root/cairn" "$test_root/recall-observation-home"
shared scripts/check-capture.py "$test_root/cairn" "$test_root/capture-home"
shared scripts/check_capture_observation.py "$test_root/cairn" "$test_root/capture-observation-home"
shared scripts/check-proposal-groups.py "$test_root/cairn" "$test_root/proposal-groups-home"
local_api_home="$test_root/api-home"
local_api_sock_bytes="$(LC_ALL=C printf '%s/api.sock' "$local_api_home" | wc -c)"
if [[ -n "$socket_root" ]] && { (( local_api_sock_bytes > 96 )) || [[ "$local_api_home" =~ [[:space:]] ]]; }; then
    local_api_home="$socket_root/api-home"
fi
shared scripts/check-local-api.py "$test_root/cairn" "$local_api_home"
drain_jobs
if [[ -n "${CAIRN_SEMANTIC_WORKER:-}" ]]; then
    python3 -B scripts/check_semantic_api.py --binary "$test_root/cairn" \
        --worker "$CAIRN_SEMANTIC_WORKER" \
        --output "${CAIRN_SEMANTIC_REPORT:-$test_root/semantic-api}"
fi
if [[ -n "${CAIRN_SEMANTIC_STREAM_WORKER:-}" ]]; then
    semantic_baseline=()
    if [[ -n "${CAIRN_SEMANTIC_BASELINE_WORKER:-}" ]]; then
        semantic_baseline=(--baseline-worker "$CAIRN_SEMANTIC_BASELINE_WORKER")
    fi
    python3 -B scripts/check_semantic_api.py --binary "$test_root/cairn" --stream \
        --worker "$CAIRN_SEMANTIC_STREAM_WORKER" "${semantic_baseline[@]}" \
        --output "${CAIRN_SEMANTIC_STREAM_REPORT:-$test_root/semantic-stream-api}"
fi
if [[ -n "${CAIRN_OPENCODE_BINARY:-}" ]]; then
    python3 -B scripts/probe-opencode.py "$CAIRN_OPENCODE_BINARY" --cairn-binary "$test_root/cairn" --check-edit --disable-thinking --output "${CAIRN_PROBE_OUTPUT:-$test_root/opencode-probe.json}"
fi
