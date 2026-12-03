#!/usr/bin/env bash
# Metadata plane: validate DATA/EC shards and update arcset health/status.
#
# Usage:
#   meta-arcset-validate.sh [--id=ID] [extra args]
#
# PACKFS_VALIDATE_STAGE selects data, ec, or all (default: all).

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

stage="${PACKFS_VALIDATE_STAGE:-all}"
log "arcset validate: arcset=${arcset_id} stage=${stage}"
"$PACKFS_BIN" arcset validate \
    --id="$arcset_id" \
    --stage="$stage" \
    "$@"
