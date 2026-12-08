#!/usr/bin/env bash
# End-to-end example: dataset plan -> DATA pack/import -> arcset -> PAD/EC
# -> validate/complete/export.
#
# This script is intentionally orchestration-only. Each step remains available
# as a separate data-* or meta-* script, and every metadata import reads the
# data-plane result file written by the preceding data step.
#
# Required:
#   PACKFS_PG_URL
#   $PACKFS_SOURCE_ROOT containing the source files
#
# Optional:
#   PACKFS_DATASET_NAME
#   PACKFS_ARCSET_NAME
#   PACKFS_EC (default 8+4)
#   PACKFS_PARTITION_CAPACITY (default 10GB)

source "$(dirname "$0")/common.sh"
require_pg
[ -d "$SOURCE_ROOT" ] || die "source directory not found: $SOURCE_ROOT"

dataset_name="${PACKFS_DATASET_NAME:-}"
arcset_name="${PACKFS_ARCSET_NAME:-packfs-$(date -u +%Y%m%d-%H%M%S)}"
shard_max_bytes="${PACKFS_SHARD_MAX_BYTES:-1073741824}"

create_args=(--root-dir="$SOURCE_ROOT")
[ -n "$dataset_name" ] && create_args+=(--name="$dataset_name")
[ -n "${PACKFS_FORMAT:-}" ] && create_args+=(--format="$PACKFS_FORMAT")
[ -n "${PACKFS_COMPRESS:-}" ] && create_args+=(--compress="$PACKFS_COMPRESS")
[ -n "${PACKFS_GROUP_REGEX:-}" ] && create_args+=(--group-regex="$PACKFS_GROUP_REGEX")
[ -n "${PACKFS_GROUP_INDEX:-}" ] && create_args+=(--group-index="$PACKFS_GROUP_INDEX")
[ -n "${PACKFS_GROUP_SIZE:-}" ] && create_args+=(--group-size="$PACKFS_GROUP_SIZE")

log "pipeline: dataset plan"
meta-dataset-create.sh "${create_args[@]}"

log "pipeline: dataset DATA pack (data plane)"
data-dataset-pack.sh --dataset-result "${RESULT_ROOT}/dataset-create.result"

log "pipeline: dataset shard import (metadata plane)"
meta-dataset-import.sh --result "${RESULT_ROOT}/dataset-pack.result"

log "pipeline: dataset mark-built"
meta-dataset-mark-built.sh --result "${RESULT_ROOT}/dataset-pack.result"

log "pipeline: dataset unpack (data plane)"
data-dataset-unpack.sh

log "pipeline: arcset create"
meta-arcset-create.sh --name="$arcset_name" --target-root="$ARC_ROOT" \
    --shard-max-bytes="$shard_max_bytes"

arcset_id="$(arcset_id_from_result)"
[ -n "$arcset_id" ] || die "arcset create did not produce an arcset_id"

log "pipeline: arcset append/import-data-shard (metadata plane)"
meta-arcset-append.sh --id="$arcset_id" \
    --dataset-result "${RESULT_ROOT}/dataset-pack.result"
dataset_uid="$(result_get "${RESULT_ROOT}/dataset-create.result" dataset_uid)"
shard_count="$(result_get "${RESULT_ROOT}/dataset-pack.result" shard_count)"
[ -n "$dataset_uid" ] || die "dataset_uid not found in dataset-create.result"
[ -n "$shard_count" ] || die "shard_count not found in dataset-pack.result"
for seq in $(seq 0 $((shard_count - 1))); do
    meta-arcset-import-data.sh --id="$arcset_id" \
        --dataset-uid="$dataset_uid" --dataset-seq="$seq"
done

log "pipeline: PAD (data plane) + import-parity (metadata plane)"
pad_root="${META_ROOT}/arcset-pad"
while read -r g s; do
    dir="${pad_root}/${g}-${s}"
    PACKFS_GROUP="$g" PACKFS_STRIPE_SEQ="$s" PACKFS_PAD_META_DIR="$dir" \
        data-arcset-pad.sh --id="$arcset_id"
    "$PACKFS_BIN" arcset import-parity --id="$arcset_id" --metadata-dir="$dir"
done < <("$PACKFS_BIN" stripe list --arcset-id="$arcset_id" --json |
    jq -r '.stripes[] | "\(.group_no) \(.stripe_seq)"')

log "pipeline: EC (data plane) + import-parity (metadata plane)"
ec_root="${META_ROOT}/arcset-ec"
while read -r g s; do
    dir="${ec_root}/${g}-${s}"
    PACKFS_GROUP="$g" PACKFS_STRIPE_SEQ="$s" PACKFS_EC_META_DIR="$dir" \
        data-arcset-ec.sh --id="$arcset_id"
    "$PACKFS_BIN" arcset import-parity --id="$arcset_id" --metadata-dir="$dir"
done < <("$PACKFS_BIN" stripe list --arcset-id="$arcset_id" --json |
    jq -r '.stripes[] | "\(.group_no) \(.stripe_seq)"')

log "pipeline: validate/complete/export (metadata plane)"
meta-arcset-validate.sh --id="$arcset_id"
"$PACKFS_BIN" arcset complete --id="$arcset_id"
meta-arcset-export.sh --id="$arcset_id"

log "pipeline complete: arcset_id=${arcset_id}"
