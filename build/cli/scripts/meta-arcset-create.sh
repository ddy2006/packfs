#!/usr/bin/env bash
# Metadata plane: define an arcset and write a reusable result file.
#
# Defaults:
#   name                : $PACKFS_ARCSET_NAME (required)
#   target root         : $PACKFS_ARC_TARGET_ROOT or $PACKFS_ARC_ROOT
#   EC                  : $PACKFS_EC or 8+4
#   partition capacity  : $PACKFS_PARTITION_CAPACITY or 10GB
#   shard max bytes     : $PACKFS_SHARD_MAX_BYTES or 1GiB
#   result              : $PACKFS_RESULT_ROOT/arcset-create.result
#
# Extra arguments are passed to `packfs arcset create`.

source "$(dirname "$0")/common.sh"
require_pg

arc_name="${PACKFS_ARCSET_NAME:-}"
arc_target="${PACKFS_ARC_TARGET_ROOT:-${ARC_ROOT}}"
ec="${PACKFS_EC:-8+4}"
capacity="${PACKFS_PARTITION_CAPACITY:-10GB}"
shard_max_bytes="${PACKFS_SHARD_MAX_BYTES:-1073741824}"
passthrough=()

while [ $# -gt 0 ]; do
    case "$1" in
        --name) arc_name="${2:-}"; shift 2 ;;
        --name=*) arc_name="${1#*=}"; shift ;;
        --target-root) arc_target="${2:-}"; shift 2 ;;
        --target-root=*) arc_target="${1#*=}"; shift ;;
        --ec) ec="${2:-}"; shift 2 ;;
        --ec=*) ec="${1#*=}"; shift ;;
        --partition-capacity) capacity="${2:-}"; shift 2 ;;
        --partition-capacity=*) capacity="${1#*=}"; shift ;;
        --shard-max-bytes) shard_max_bytes="${2:-}"; shift 2 ;;
        --shard-max-bytes=*) shard_max_bytes="${1#*=}"; shift ;;
        *) passthrough+=("$1"); shift ;;
    esac
done

[ -n "$arc_name" ] || die "set PACKFS_ARCSET_NAME or pass --name"
[ -n "$arc_target" ] || die "arcset target root is empty"
[ -n "$ec" ] || die "arcset EC is empty"
[ -n "$capacity" ] || die "arcset partition capacity is empty"
[ -n "$shard_max_bytes" ] || die "arcset shard max bytes is empty"

mkdir -p "$arc_target" "$RESULT_ROOT"
result="${PACKFS_ARCSET_CREATE_RESULT:-${RESULT_ROOT}/arcset-create.result}"
rm -f "$result"
out="$(mktemp)"
trap 'rm -f "$out"' EXIT

log "arcset create: name=${arc_name} target=${arc_target} ec=${ec}"
"$PACKFS_BIN" arcset create \
    --name="$arc_name" \
    --target-root="$arc_target" \
    --ec="$ec" \
    --partition-capacity="$capacity" \
    --shard-max-bytes="$shard_max_bytes" \
    "${passthrough[@]}" | tee "$out"

arcset_id="$(jq -r '.arcset_id // empty' "$out")"
[ -n "$arcset_id" ] || die "arcset create did not return arcset_id"

tmp="${result}.tmp.$$"
{
    write_result_header
    printf 'arcset_id\t%s\n' "$arcset_id"
    printf 'target_root\t%s\n' "$arc_target"
    printf 'ec\t%s\n' "$ec"
    printf 'dataset_db\t%s\n' "$DATASET_DB"
} > "$tmp"
mv "$tmp" "$result"

log "result: $result"
