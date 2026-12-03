#!/usr/bin/env bash
# Metadata plane: import data-plane shard metadata into the dataset SQLite.
#
# Consumes the result file written by data-dataset-pack.sh:
#   $PACKFS_RESULT_ROOT/dataset-pack.result
#
# Usage:
#   meta-dataset-import.sh [--result FILE] [extra dataset import-shard args]
#
# The result filename is the handoff contract: data-plane scripts write it,
# metadata-plane scripts read it instead of rediscovering shard paths.

source "$(dirname "$0")/common.sh"

result="${PACKFS_DATASET_PACK_RESULT:-${RESULT_ROOT}/dataset-pack.result}"
if [ "${1:-}" = "--result" ]; then
    [ $# -ge 2 ] || die "--result requires a file argument"
    result="$2"
    shift 2
fi
require_result "$result"

db="$(result_get "$result" dataset_db)"
db="${db:-$DATASET_DB}"

found=0
while IFS=$'\t' read -r key value; do
    case "$key" in
        ''|'#'*) continue ;;
        metadata_dir) ;;
        *) continue ;;
    esac
    [ -n "$value" ] || die "empty metadata_dir in $result"
    require_metadata_dir "$value"
    log "dataset import-shard: metadata_dir=${value}"
    "$PACKFS_BIN" dataset import-shard \
        --dataset-db="$db" \
        --metadata-dir="$value" \
        "$@"
    found=1
done < "$result"

[ "$found" -eq 1 ] || die "no metadata_dir records in $result"
