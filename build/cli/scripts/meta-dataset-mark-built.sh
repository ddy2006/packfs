#!/usr/bin/env bash
# Metadata plane: validate packed DATA shards and freeze the dataset SQLite.
#
# Usage:
#   meta-dataset-mark-built.sh [--result dataset-pack.result]
#
# With --result, the dataset DB is read from the data-plane result file. Without
# it, the default result file is used when PACKFS_DATASET_DB is not set.

source "$(dirname "$0")/common.sh"

result="${PACKFS_DATASET_PACK_RESULT:-${RESULT_ROOT}/dataset-pack.result}"
result_explicit=0
if [ "${1:-}" = "--result" ]; then
    [ $# -ge 2 ] || die "--result requires a file argument"
    result="$2"
    result_explicit=1
    shift 2
elif [[ "${1:-}" == --result=* ]]; then
    result="${1#*=}"
    result_explicit=1
    shift
fi

db="$DATASET_DB"
if [ "$result_explicit" -eq 1 ] || [ -z "${PACKFS_DATASET_DB:-}" ]; then
    if [ -f "$result" ]; then
        result_db="$(result_get "$result" dataset_db)"
        [ -n "$result_db" ] || die "no dataset_db in $result"
        db="$result_db"
    elif [ "$result_explicit" -eq 1 ]; then
        die "result file not found: $result"
    fi
fi

log "dataset mark-built: db=${db}"
"$PACKFS_BIN" dataset mark-built --dataset-db="$db" "$@"
