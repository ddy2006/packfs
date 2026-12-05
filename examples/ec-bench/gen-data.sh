#!/usr/bin/env bash
# Generate large, non-zero EC test data for one 8+4 stripe.
#
# Naming follows the arcset DATA shard convention:
#   <partition>/<seq>D-<dataset_key>-<original>.<ext>
# out_dir is the arcset global root; partition directories are created directly
# under it, matching $STORE_ROOT/arcsets/<arcset_key>/<partition>/...
# For k=8, m=4, raid3, group 0, stripe 0:
#   00/000D-dsbench01-0000.bin
#   ...
#   07/000D-dsbench01-0007.bin
#
# Each file gets an independent AES-256-CTR key/IV. File sizes vary slightly
# below the requested size, so a single file still fits the 100GB shard limit.
# Do not use exact-size assumptions downstream.
#
# Usage:
#   ./gen-data.sh 25  /data/packfs-ec-test/source/S25g
#   ./gen-data.sh 100 /data/packfs-ec-test/source/S100g
#
# Environment:
#   FILES=8              number of DATA shards
#   DATASET_KEY=dsbench01
#   STRIPE_SEQ=0
#   VARIATION_PCT=2      file size variation, 0..20
#   EXT=bin
#   FORCE=0              set 1 to overwrite existing files
#
# Outputs:
#   <out_dir>/manifest.tsv
#   <out_dir>/generation.log

set -euo pipefail

if [ "$#" -ne 2 ]; then
    echo "usage: $0 <size_gb> <out_dir>" >&2
    exit 2
fi

SIZE_GB="$1"
OUT_DIR="$2"
FILES="${FILES:-8}"
DATASET_KEY="${DATASET_KEY:-dsbench01}"
STRIPE_SEQ="${STRIPE_SEQ:-0}"
VARIATION_PCT="${VARIATION_PCT:-2}"
EXT="${EXT:-bin}"
FORCE="${FORCE:-0}"

case "$SIZE_GB" in
    ''|*[!0-9]*)
        echo "ERROR: size_gb must be an integer, got: $SIZE_GB" >&2
        exit 2
        ;;
esac
if [ "$SIZE_GB" -le 0 ]; then
    echo "ERROR: size_gb must be positive" >&2
    exit 2
fi
if [ "$FILES" -le 0 ] || [ "$FILES" -gt 24 ]; then
    echo "ERROR: FILES must be 1..24" >&2
    exit 2
fi
if [ "$VARIATION_PCT" -lt 0 ] || [ "$VARIATION_PCT" -gt 20 ]; then
    echo "ERROR: VARIATION_PCT must be 0..20" >&2
    exit 2
fi
if [[ ! "$DATASET_KEY" =~ ^[A-Za-z0-9_]+$ ]]; then
    echo "ERROR: DATASET_KEY must match [A-Za-z0-9_]+" >&2
    exit 2
fi
if [[ ! "$EXT" =~ ^[A-Za-z0-9]+$ ]]; then
    echo "ERROR: EXT must be alphanumeric" >&2
    exit 2
fi

for cmd in openssl head stat date; do
    if ! command -v "$cmd" >/dev/null 2>&1; then
        echo "ERROR: command not found: $cmd" >&2
        exit 2
    fi
done
if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
    echo "ERROR: need sha256sum or shasum" >&2
    exit 2
fi

sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    else
        shasum -a 256 "$1" | awk '{print $1}'
    fi
}

stat_bytes() {
    if stat -c '%s' "$1" >/dev/null 2>&1; then
        stat -c '%s' "$1"
    else
        stat -f '%z' "$1"
    fi
}

mkdir -p "$OUT_DIR"
MANIFEST="$OUT_DIR/manifest.tsv"
LOG="$OUT_DIR/generation.log"
TARGET_BYTES=$((SIZE_GB * 1000000000))
START_TS=$(date +%s)

{
    echo "start $(date '+%Y-%m-%dT%H:%M:%S%z')"
    echo "size_gb=$SIZE_GB target_bytes=$TARGET_BYTES files=$FILES dataset_key=$DATASET_KEY"
    echo "stripe_seq=$STRIPE_SEQ variation_pct=$VARIATION_PCT ext=$EXT"
} | tee "$LOG"

printf 'partition\tstripe_seq\tpos\tdataset_key\ttype\tpath\tbytes\tsha256\n' > "$MANIFEST"

for i in $(seq 0 $((FILES - 1))); do
    part=$(printf '%02d' "$i")
    orig=$(printf '%04d' "$i")
    seq_field=$(printf '%03d' "$STRIPE_SEQ")
    rel="${part}/${seq_field}D-${DATASET_KEY}-${orig}.${EXT}"
    path="$OUT_DIR/$rel"

    # Vary size downward by 0..VARIATION_PCT, so the file never exceeds the
    # target and still fits a shard_max_bytes equal to the target size.
    delta=$(( TARGET_BYTES * VARIATION_PCT * (RANDOM % 1001) / 100000 ))
    bytes=$((TARGET_BYTES - delta))
    if [ "$bytes" -le 0 ]; then
        bytes=$TARGET_BYTES
    fi

    mkdir -p "$(dirname "$path")"

    if [ -s "$path" ] && [ "$FORCE" != "1" ]; then
        actual=$(stat_bytes "$path")
        echo "skip existing $rel bytes=$actual" | tee -a "$LOG"
        bytes=$actual
    else
        echo "generate $rel bytes=$bytes ($(awk -v b="$bytes" 'BEGIN{printf "%.3f", b/1000000000}') GB)" | tee -a "$LOG"
        key=$(openssl rand -hex 32)
        iv=$(openssl rand -hex 16)
        head -c "$bytes" /dev/zero \
            | openssl enc -aes-256-ctr -K "$key" -iv "$iv" -nosalt \
            > "$path"
        actual=$(stat_bytes "$path")
        if [ "$actual" -ne "$bytes" ]; then
            echo "ERROR: $rel expected $bytes bytes, got $actual" >&2
            exit 1
        fi
    fi

    sum=$(sha256_file "$path")
    printf '%s\t%s\t%s\t%s\tDATA\t%s\t%s\t%s\n' \
        "$part" "$STRIPE_SEQ" "$i" "$DATASET_KEY" "$rel" "$actual" "$sum" \
        >> "$MANIFEST"
done

END_TS=$(date +%s)
TOTAL_BYTES=$(awk -F'\t' 'NR>1 {s+=$7} END{print s+0}' "$MANIFEST")
TOTAL_FILES=$(awk 'NR>1 {n++} END{print n+0}' "$MANIFEST")
ELAPSED=$((END_TS - START_TS))
RATE_MBPS=$(awk -v b="$TOTAL_BYTES" -v s="$ELAPSED" 'BEGIN{if (s>0) printf "%.1f", b/1000000/s; else print "0"}')

{
    echo "end $(date '+%Y-%m-%dT%H:%M:%S%z')"
    echo "files=$TOTAL_FILES total_bytes=$TOTAL_BYTES elapsed_s=$ELAPSED rate_mb_s=$RATE_MBPS"
    echo "manifest=$MANIFEST"
} | tee -a "$LOG"

echo "done: $OUT_DIR ($TOTAL_FILES files, $TOTAL_BYTES bytes, ${ELAPSED}s, ${RATE_MBPS} MB/s)"
