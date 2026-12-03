#!/usr/bin/env bash
# Metadata plane: generate arcset.json.
#
# Usage:
#   meta-arcset-export.sh [--id=ID] [extra args]
#
# PACKFS_EXPORT_ROOT defaults to $PACKFS_ARC_ROOT.

source "$(dirname "$0")/common.sh"
require_pg

arcset_id="${PACKFS_ARCSET_ID:-}"
if [ "${1:-}" = "--id" ]; then
    [ $# -ge 2 ] || die "--id requires an argument"
    arcset_id="$2"
    shift 2
elif [[ "${1:-}" == --id=* ]]; then
    arcset_id="${1#*=}"
    shift
fi
if [ -z "$arcset_id" ]; then
    arcset_id="$(arcset_id_from_result)"
fi
[ -n "$arcset_id" ] || die "arcset ID not found; pass --id or create arcset-create.result"

export_root="${PACKFS_EXPORT_ROOT:-${ARC_ROOT}}"
mkdir -p "$export_root"
log "arcset export: arcset=${arcset_id} target=${export_root}"
"$PACKFS_BIN" arcset export \
    --id="$arcset_id" \
    --target-root="$export_root" \
    "$@"
