#!/usr/bin/env bash
# Metadata plane: import a stripe recover result.
#
# Usage:
#   meta-arcset-import-recovered.sh [--id=ID] [--result FILE]
#
# The TSV shape determines the target command:
#   recovered DATA metadata (13 columns) -> arcset import-recovered
#   EC/PAD metadata (11 columns)         -> arcset import-parity
# Dataset pack metadata (8 columns) is consumed by meta-dataset-import.sh.

source "$(dirname "$0")/common.sh"
require_pg

arcset_id="${PACKFS_ARCSET_ID:-}"
result="${PACKFS_RECOVER_RESULT:-${RESULT_ROOT}/arcset-recover.result}"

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
        --result)
            [ $# -ge 2 ] || die "--result requires a file argument"
            result="$2"
            shift 2
            ;;
        --result=*)
            result="${1#*=}"
            shift
            ;;
        *)
            die "unknown option: $1"
            ;;
    esac
done

require_result "$result"
if [ -z "$arcset_id" ]; then
    arcset_id="$(arcset_id_from_result)"
fi
result_arcset_id="$(result_get "$result" arcset_id)"
if [ -n "$result_arcset_id" ]; then
    if [ -z "$arcset_id" ]; then
        arcset_id="$result_arcset_id"
    elif [ "$arcset_id" != "$result_arcset_id" ]; then
        die "result $result belongs to arcset $result_arcset_id, not $arcset_id"
    fi
fi
[ -n "$arcset_id" ] || die "arcset ID not found; pass --id or use a result file"

meta="$(result_get "$result" metadata_dir)"
[ -n "$meta" ] || die "no metadata_dir in $result"
require_metadata_dir "$meta"

columns="$(awk -F '\t' 'NR == 1 { print NF; exit }' "${meta}/shards.tsv")"
case "$columns" in
    13)
        log "arcset import-recovered (DATA): arcset=${arcset_id} metadata_dir=${meta}"
        "$PACKFS_BIN" arcset import-recovered \
            --id="$arcset_id" \
            --metadata-dir="$meta"
        ;;
    11)
        log "arcset import-parity (EC/PAD): arcset=${arcset_id} metadata_dir=${meta}"
        "$PACKFS_BIN" arcset import-parity \
            --id="$arcset_id" \
            --metadata-dir="$meta"
        ;;
    *)
        die "unexpected shards.tsv column count ${columns:-0} in $meta"
        ;;
esac
