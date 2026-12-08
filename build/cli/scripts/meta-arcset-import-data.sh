#!/usr/bin/env bash
# Metadata plane: register one packed dataset DATA shard in an arcset.
#
# Usage:
#   meta-arcset-import-data.sh [--id=ID] --dataset-uid=UID --dataset-seq=N [extra args]

source "$(dirname "$0")/common.sh"
require_pg

arcset_id="${PACKFS_ARCSET_ID:-}"
dataset_uid=""
dataset_seq=""
passthrough=()

while [ $# -gt 0 ]; do
    case "$1" in
        --id)
            [ $# -ge 2 ] || die "--id requires an argument"
            arcset_id="$2"
            shift 2
            ;;
        --id=*)
            arcset_id="${1#*=}"
            shift
            ;;
        --dataset-uid)
            [ $# -ge 2 ] || die "--dataset-uid requires an argument"
            dataset_uid="$2"
            shift 2
            ;;
        --dataset-uid=*)
            dataset_uid="${1#*=}"
            shift
            ;;
        --dataset-seq)
            [ $# -ge 2 ] || die "--dataset-seq requires an argument"
            dataset_seq="$2"
            shift 2
            ;;
        --dataset-seq=*)
            dataset_seq="${1#*=}"
            shift
            ;;
        *)
            passthrough+=("$1")
            shift
            ;;
    esac
done

if [ -z "$arcset_id" ]; then
    arcset_id="$(arcset_id_from_result)"
fi
[ -n "$arcset_id" ] || die "arcset ID not found; pass --id or create arcset-create.result"
[ -n "$dataset_uid" ] || die "--dataset-uid is required"
[ -n "$dataset_seq" ] || die "--dataset-seq is required"

log "arcset import-data-shard: arcset=${arcset_id} dataset_uid=${dataset_uid} seq=${dataset_seq}"
"$PACKFS_BIN" arcset import-data-shard \
    --id="$arcset_id" \
    --dataset-uid="$dataset_uid" \
    --dataset-seq="$dataset_seq" \
    "${passthrough[@]}"
