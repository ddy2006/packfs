#!/usr/bin/env bash
# Metadata plane: create a dataset plan and write a reusable result file.
#
# Defaults:
#   source root : $PACKFS_SOURCE_ROOT
#   SQLite      : $PACKFS_DATASET_DB
#   shard root  : $PACKFS_SHARD_ROOT
#   shard max   : $PACKFS_SHARD_MAX_BYTES or 1GiB
#   result      : $PACKFS_RESULT_ROOT/dataset-create.result
#
# Extra arguments are passed to `packfs dataset create`; they can override the
# defaults above (for example --root-dir=... --name=... --format=...).

source "$(dirname "$0")/common.sh"

shard_max_bytes="${PACKFS_SHARD_MAX_BYTES:-1073741824}"

ensure_dirs
mkdir -p "$(dirname "$DATASET_DB")" "$SHARD_ROOT"

result="${PACKFS_DATASET_CREATE_RESULT:-${RESULT_ROOT}/dataset-create.result}"
rm -f "$result"
out="$(mktemp)"
trap 'rm -f "$out"' EXIT

log "dataset create: root=${SOURCE_ROOT} db=${DATASET_DB} shard_root=${SHARD_ROOT}"
"$PACKFS_BIN" dataset create \
    --root-dir="$SOURCE_ROOT" \
    --dataset-db="$DATASET_DB" \
    --shard-root="$SHARD_ROOT" \
    --shard-max-bytes="$shard_max_bytes" \
    "$@" | tee "$out"

uid="$(jq -r '.dataset_uid // empty' "$out")"
count="$(jq -r '.shard_count // empty' "$out")"
sqlite_path="$(jq -r '.sqlite_path // empty' "$out")"
[ -n "$uid" ] || die "dataset create did not return dataset_uid"
[ -n "$count" ] || die "dataset create did not return shard_count"
sqlite_path="${sqlite_path:-$DATASET_DB}"

tmp="${result}.tmp.$$"
{
    write_result_header
    printf 'dataset_uid\t%s\n' "$uid"
    printf 'shard_count\t%s\n' "$count"
    printf 'dataset_db\t%s\n' "$sqlite_path"
    printf 'shard_root\t%s\n' "$SHARD_ROOT"
} > "$tmp"
mv "$tmp" "$result"

log "result: $result"
