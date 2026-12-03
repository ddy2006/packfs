#!/usr/bin/env bash
# Data plane: pack every planned dataset shard into files and metadata
# fragments. No SQLite or PostgreSQL writes happen here.
#
# Output:
#   $PACKFS_META_ROOT/dataset-pack/<seq>/{shards.tsv,replicas.tsv}
#   $PACKFS_RESULT_ROOT/dataset-pack.result   (metadata_dir records)
#
# Input:
#   $PACKFS_DATASET_DB, or --dataset-result FILE from meta-dataset-create.sh
#
# The metadata-plane importer consumes the result file by name:
#   meta-dataset-import.sh --result .../dataset-pack.result

source "$(dirname "$0")/common.sh"

dataset_result=""
if [ "${1:-}" = "--dataset-result" ]; then
    [ $# -ge 2 ] || die "--dataset-result requires a file argument"
    dataset_result="$2"
    shift 2
elif [[ "${1:-}" == --dataset-result=* ]]; then
    dataset_result="${1#*=}"
    shift
fi
if [ -n "$dataset_result" ]; then
    require_result "$dataset_result"
    dataset_db="$(result_get "$dataset_result" dataset_db)"
    [ -n "$dataset_db" ] || die "no dataset_db in $dataset_result"
    DATASET_DB="$dataset_db"
fi

ensure_dirs
mkdir -p "${META_ROOT}/dataset-pack"

result="${PACKFS_DATASET_PACK_RESULT:-${RESULT_ROOT}/dataset-pack.result}"
rm -f "$result"
shards_json="$("$PACKFS_BIN" dataset list-shards --dataset-db="$DATASET_DB")"
shard_count="$(printf '%s' "$shards_json" | jq 'length')"
[ "$shard_count" -gt 0 ] || die "dataset has no planned shards: $DATASET_DB"

tmp="${result}.tmp.$$"
{
    write_result_header
    printf 'dataset_db\t%s\n' "$DATASET_DB"
    printf 'shard_count\t%s\n' "$shard_count"
} > "$tmp"

log "packing ${shard_count} dataset shards"
for seq in $(seq 0 $((shard_count - 1))); do
    meta="${META_ROOT}/dataset-pack/${seq}"
    log "shard pack: seq=${seq} metadata_out=${meta}"
    "$PACKFS_BIN" shard pack \
        --dataset-db="$DATASET_DB" \
        --dataset-seq="$seq" \
        --metadata-out="$meta" \
        "$@" >/dev/null
    require_metadata_dir "$meta"
    printf 'metadata_dir\t%s\n' "$meta" >> "$tmp"
done

mv "$tmp" "$result"
log "result: $result"
