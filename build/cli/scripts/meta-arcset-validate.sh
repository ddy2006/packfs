#!/usr/bin/env bash
# Metadata plane: validate DATA/PAD shards of every stripe.
#
# Usage:
#   meta-arcset-validate.sh [--id=ID]
#
# Stripe validate is data-plane read-only; it never updates health/status.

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

failed=0
while read -r g s; do
    log "stripe validate: arcset=${arcset_id} group=${g} stripe=${s}"
    if ! "$PACKFS_BIN" stripe validate \
        --arcset-id="$arcset_id" \
        --group="$g" \
        --stripe-seq="$s" "$@"; then
        failed=1
    fi
done < <("$PACKFS_BIN" stripe list --arcset-id="$arcset_id" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
')

[ "$failed" -eq 0 ] || die "one or more stripes failed validation"
