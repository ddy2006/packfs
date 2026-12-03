#!/usr/bin/env bash
# Data plane: unpack dataset DATA shards into the target directory.
#
# Extra arguments are passed to `packfs shard unpack`; use --dataset-seq=N to
# unpack a single shard.

source "$(dirname "$0")/common.sh"

ensure_dirs
mkdir -p "$UNPACK_ROOT"

log "dataset unpack: db=${DATASET_DB} target=${UNPACK_ROOT}"
"$PACKFS_BIN" shard unpack \
    --dataset-db="$DATASET_DB" \
    --target-root="$UNPACK_ROOT" \
    "$@"
