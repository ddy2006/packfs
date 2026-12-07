#!/usr/bin/env bash
# Metadata plane: import EC/PAD metadata produced by data-arcset-pad.sh or
# data-arcset-ec.sh.
#
# Usage:
#   meta-arcset-import-ec.sh [--id=ID] [--result FILE ...] [RESULT_FILE ...]
#
# With no result arguments, the default result files are:
#   $PACKFS_RESULT_ROOT/arcset-pad.result
#   $PACKFS_RESULT_ROOT/arcset-ec.result
#
# The result filename is the handoff contract; metadata is never re-derived.

source "$(dirname "$0")/common.sh"
require_pg

arcset_id="${PACKFS_ARCSET_ID:-}"
result_files=()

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
            result_files+=("$2")
            shift 2
            ;;
        --result=*)
            result_files+=("${1#*=}")
            shift
            ;;
        -*)
            die "unknown option: $1"
            ;;
        *)
            result_files+=("$1")
            shift
            ;;
    esac
done

if [ ${#result_files[@]} -eq 0 ]; then
    for candidate in \
        "${RESULT_ROOT}/arcset-pad.result" \
        "${RESULT_ROOT}/arcset-ec.result"; do
        [ -f "$candidate" ] && result_files+=("$candidate")
    done
fi
[ ${#result_files[@]} -gt 0 ] || die "no result files; pass --result FILE"
if [ -z "$arcset_id" ]; then
    arcset_id="$(arcset_id_from_result)"
fi

found=0
for result in "${result_files[@]}"; do
    require_result "$result"
    result_arcset_id="$(result_get "$result" arcset_id)"
    if [ -n "$result_arcset_id" ]; then
        if [ -z "$arcset_id" ]; then
            arcset_id="$result_arcset_id"
        elif [ "$arcset_id" != "$result_arcset_id" ]; then
            die "result $result belongs to arcset $result_arcset_id, not $arcset_id"
        fi
    fi

    while IFS=$'\t' read -r key value; do
        case "$key" in
            ''|'#'*) continue ;;
            metadata_dir) ;;
            *) continue ;;
        esac
        [ -n "$value" ] || die "empty metadata_dir in $result"
        require_metadata_dir "$value"
        log "arcset import-parity: arcset=${arcset_id} metadata_dir=${value}"
        "$PACKFS_BIN" arcset import-parity \
            --id="$arcset_id" \
            --metadata-dir="$value"
        found=1
    done < "$result"
done

[ "$found" -eq 1 ] || die "no metadata_dir records in result files"
