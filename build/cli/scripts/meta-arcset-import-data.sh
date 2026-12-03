#!/usr/bin/env bash
# Metadata plane: register all packed dataset DATA shards in an arcset.
#
# Usage:
#   meta-arcset-import-data.sh [--id=ID] [extra args]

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

log "arcset import-data: arcset=${arcset_id}"
"$PACKFS_BIN" arcset import-data --id="$arcset_id" "$@"
