#!/usr/bin/env bash
# Metadata plane: register the dataset plan with an arcset.
#
# Arcset ID resolution order:
#   1. --id=ID
#   2. PACKFS_ARCSET_ID
#   3. arcset_id from $PACKFS_RESULT_ROOT/arcset-create.result
#
# Dataset DB resolution:
#   --dataset-result FILE (dataset-create.result or dataset-pack.result)
#   otherwise $PACKFS_DATASET_DB.

source "$(dirname "$0")/common.sh"
require_pg

arcset_id="${PACKFS_ARCSET_ID:-}"
dataset_result=""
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
        --dataset-result)
            [ $# -ge 2 ] || die "--dataset-result requires a file argument"
            dataset_result="$2"
            shift 2
            ;;
        --dataset-result=*)
            dataset_result="${1#*=}"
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

db="$DATASET_DB"
if [ -n "$dataset_result" ]; then
    require_result "$dataset_result"
    result_db="$(result_get "$dataset_result" dataset_db)"
    [ -n "$result_db" ] || die "no dataset_db in $dataset_result"
    db="$result_db"
fi

log "arcset append: arcset=${arcset_id} dataset_db=${db}"
"$PACKFS_BIN" arcset append \
    --id="$arcset_id" \
    --dataset-db="$db" \
    "${passthrough[@]}"
