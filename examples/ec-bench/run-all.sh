#!/usr/bin/env bash
# Run the EC benchmark sizes sequentially in the background.
#
# Default order is 25 -> 100 -> 50 -> 200 (200 GB last because it is the
# largest). After each successful case, only the generated shard/arcset/meta/
# dataset files are removed; logs and results.csv are kept.
#
# Status:
#   $PACKFS_EC_ROOT/run-all.status
# Log:
#   $PACKFS_EC_ROOT/run-all.log
#
# Usage:
#   nohup setsid bash examples/ec-bench/run-all.sh >/dev/null 2>&1 &
#
# Override order with PACKFS_EC_SIZES="25 50 100 200". Data-plane mode is
# controlled by PACKFS_EC_IO_MODE=stream|legacy and PACKFS_EC_PRELOAD=auto|0|1.

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
source "$SCRIPT_DIR/setup.sh"

SIZES="${PACKFS_EC_SIZES:-25 100 50 200}"
STATUS="$ROOT/run-all.status"
LOG="$ROOT/run-all.log"
LOCK="$ROOT/run-all.lock"
CURRENT_SIZE=""
CURRENT_PHASE="start"

log() {
    printf '%s %s\n' "$(date '+%Y-%m-%dT%H:%M:%S%z')" "$*" | tee -a "$LOG" >&2
}

status() {
    local text="$*"
    printf '%s\n' "$text" > "${STATUS}.tmp.$$"
    mv -f -- "${STATUS}.tmp.$$" "$STATUS"
    log "$text"
}

on_error() {
    local rc=$?
    status "FAILED size=${CURRENT_SIZE:-none} phase=${CURRENT_PHASE:-unknown} rc=$rc time=$(date '+%Y-%m-%dT%H:%M:%S%z')"
    exit "$rc"
}
trap on_error ERR

mkdir -p "$ROOT"
exec 9>"$LOCK"
if ! flock -n 9; then
    printf 'ERROR: another run-all.sh is already running: %s\n' "$LOCK" >&2
    exit 1
fi

: > "$LOG"
status "RUNNING phase=start time=$(date '+%Y-%m-%dT%H:%M:%S%z') sizes=$SIZES pid=$$"
log "root=$ROOT cli_image=${CLI_IMAGE:-auto} pg_container=$PG_CONTAINER pg_port=$PG_PORT io_mode=${PACKFS_EC_IO_MODE:-stream} preload=${PACKFS_EC_PRELOAD:-auto}"

for CURRENT_SIZE in $SIZES; do
    CURRENT_PHASE="run"
    status "RUNNING size=$CURRENT_SIZE phase=run time=$(date '+%Y-%m-%dT%H:%M:%S%z')"
    log "begin size=$CURRENT_SIZE"

    "$SCRIPT_DIR/run-case.sh" "$CURRENT_SIZE" --fresh >>"$LOG" 2>&1

    CURRENT_PHASE="cleanup"
    status "RUNNING size=$CURRENT_SIZE phase=cleanup time=$(date '+%Y-%m-%dT%H:%M:%S%z')"
    "$SCRIPT_DIR/run-case.sh" "$CURRENT_SIZE" --cleanup >>"$LOG" 2>&1

    CURRENT_PHASE="done"
    status "RUNNING size=$CURRENT_SIZE phase=done time=$(date '+%Y-%m-%dT%H:%M:%S%z')"
    log "end size=$CURRENT_SIZE"
done

CURRENT_PHASE="done"
status "DONE time=$(date '+%Y-%m-%dT%H:%M:%S%z') sizes=$SIZES"
