#!/usr/bin/env bash
# Shared paths and helpers for packfs CLI container scripts.
#
# All paths default under /work. Mount the host work directory at the same
# absolute path inside the container because dataset metadata stores absolute
# shard_root paths.

set -euo pipefail

PACKFS_BIN="${PACKFS_BIN:-packfs}"
PACKFS_WORK_ROOT="${PACKFS_WORK_ROOT:-/work}"

SOURCE_ROOT="${PACKFS_SOURCE_ROOT:-${PACKFS_WORK_ROOT}/source}"
DATASET_DB="${PACKFS_DATASET_DB:-${PACKFS_WORK_ROOT}/dataset/dataset.db}"
SHARD_ROOT="${PACKFS_SHARD_ROOT:-${PACKFS_WORK_ROOT}/dataset/shard}"
UNPACK_ROOT="${PACKFS_UNPACK_ROOT:-${PACKFS_WORK_ROOT}/unpack}"
META_ROOT="${PACKFS_META_ROOT:-${PACKFS_WORK_ROOT}/meta}"
ARC_ROOT="${PACKFS_ARC_ROOT:-${PACKFS_WORK_ROOT}/arcset}"
RESULT_ROOT="${PACKFS_RESULT_ROOT:-${PACKFS_WORK_ROOT}/results}"

log() {
    printf '==> %s\n' "$*" >&2
}

die() {
    printf 'ERROR: %s\n' "$*" >&2
    exit 1
}

require_cmd() {
    command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

require_pg() {
    [ -n "${PACKFS_PG_URL:-}" ] || die "PACKFS_PG_URL is required for this command"
}

ensure_dirs() {
    mkdir -p \
        "$(dirname "$DATASET_DB")" \
        "$SHARD_ROOT" \
        "$UNPACK_ROOT" \
        "$META_ROOT" \
        "$ARC_ROOT" \
        "$RESULT_ROOT"
}

# Result files are tab-separated key/value records. Data-plane scripts write
# them; metadata-plane scripts consume them via --result. The first line is a
# format marker and is ignored by result_get/result_list.
write_result_header() {
    printf '# packfs result v1\n'
}

result_get() {
    local file="$1" key="$2"
    [ -f "$file" ] || return 0
    awk -F '\t' -v k="$key" '$1 == k { print $2; exit }' "$file"
}

result_list() {
    local file="$1" key="$2"
    [ -f "$file" ] || return 0
    awk -F '\t' -v k="$key" '$1 == k { print $2 }' "$file"
}

arcset_id_from_result() {
    local file="${1:-${RESULT_ROOT}/arcset-create.result}"
    result_get "$file" arcset_id
}

require_result() {
    local file="$1"
    [ -f "$file" ] || die "result file not found: $file"
}

require_metadata_dir() {
    local dir="$1"
    [ -d "$dir" ] || die "metadata directory not found: $dir"
    [ -f "${dir}/shards.tsv" ] || die "missing ${dir}/shards.tsv"
    [ -f "${dir}/replicas.tsv" ] || die "missing ${dir}/replicas.tsv"
}

require_cmd "$PACKFS_BIN"
require_cmd jq
