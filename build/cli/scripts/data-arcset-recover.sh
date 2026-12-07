#!/usr/bin/env bash
# Data plane: reconstruct a missing DATA shard from its stripe.
#
# Output:
#   $PACKFS_META_ROOT/arcset-recover/{shards.tsv,replicas.tsv}
#   $PACKFS_RESULT_ROOT/arcset-recover.result
#
# The result file is consumed by meta-arcset-import-recovered.sh.
# stripe recover rebuilds DATA shards only; use stripe ec to repair EC.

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

group="${PACKFS_GROUP:-0}"
stripe_seq="${PACKFS_STRIPE_SEQ:-}"
[ -n "$stripe_seq" ] || die "PACKFS_STRIPE_SEQ is required"

ensure_dirs
meta="${PACKFS_RECOVER_META_DIR:-${META_ROOT}/arcset-recover}"
result="${PACKFS_RECOVER_RESULT:-${RESULT_ROOT}/arcset-recover.result}"
rm -f "$result"
out="$(mktemp)"
trap 'rm -f "$out"' EXIT

log "stripe recover: arcset=${arcset_id} group=${group} stripe=${stripe_seq} metadata_out=${meta}"
"$PACKFS_BIN" stripe recover \
    --arcset-id="$arcset_id" \
    --group="$group" \
    --stripe-seq="$stripe_seq" \
    --metadata-out="$meta" \
    "$@" | tee "$out"
require_metadata_dir "$meta"

tmp="${result}.tmp.$$"
{
    write_result_header
    printf 'arcset_id\t%s\n' "$arcset_id"
    printf 'metadata_dir\t%s\n' "$meta"
    printf 'type\tRECOVER\n'
} > "$tmp"
mv "$tmp" "$result"

log "result: $result"
