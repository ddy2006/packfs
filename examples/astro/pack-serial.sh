#!/bin/bash
# 完整串行 dataset 打包流程（gen-plan -> create --plan-file -> pack）
#
# Usage: bash pack-serial.sh [dataset-1.def]
#
# 环境变量:
#   PACKFS_BIN           packfs 二进制路径（默认 packfs）
#   DATA_ROOT            输出根目录（默认 ./data）
#   SOURCE_ROOT          原始数据根目录（默认 DATA_ROOT）
#   SHARD_MAX_BYTES      dataset shard 上限（默认 10MiB）

set -e

PACKFS="${PACKFS_BIN:-packfs}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
DEF="${1:-$SCRIPT_DIR/dataset-1.def}"

DATA_ROOT="${DATA_ROOT:-./data}"
SOURCE_ROOT="${SOURCE_ROOT:-$DATA_ROOT}"
DAT_DIR="$SOURCE_ROOT/dat"
SHARD_DIR="$DATA_ROOT/shard"
DB_DIR="$DATA_ROOT/db"
META_DIR="$DATA_ROOT/meta"
UNPACK_DIR="$DATA_ROOT/unpack"
DS_DB="$DB_DIR/dataset.db"
PLAN_TSV="$DATA_ROOT/plan.tsv"
SHARD_MAX_BYTES="${SHARD_MAX_BYTES:-10485760}"

DS_NAME=$(awk '/^  name:/{print $2}' "$DEF")
FORMAT=$(awk '/^  format:/{print $2}' "$DEF")
COMPRESS=$(awk '/^  compress:/{print $2}' "$DEF")
GROUP_SIZE=$(awk '/^  group_size:/{print $2}' "$DEF")
[ -z "$FORMAT" ] && FORMAT=bin
[ -z "$GROUP_SIZE" ] && GROUP_SIZE=40

rm -rf "$SHARD_DIR" "$DB_DIR" "$META_DIR" "$UNPACK_DIR"
mkdir -p "$SHARD_DIR" "$DB_DIR" "$META_DIR" "$UNPACK_DIR"

echo "========================================"
echo "Dataset:   $DS_NAME"
echo "Data:      $DAT_DIR"
echo "Shards:    $SHARD_DIR"
echo "DB:        $DS_DB"
echo "Format:    $FORMAT"
echo "Compress:  ${COMPRESS:-none}"
echo "Group:     channel, max $GROUP_SIZE files/shard"
echo "========================================"

if [ ! -d "$DAT_DIR/$DS_NAME" ]; then
  echo "ERROR: data dir not found: $DAT_DIR/$DS_NAME" >&2
  echo "       Run 'bash simulate.sh' first." >&2
  exit 1
fi

START_TOTAL=$(date +%s)

echo ""
echo ">>> Step 1: gen plan + dataset create"
START=$SECONDS
python3 "$SCRIPT_DIR/gen-plan.py" \
  --def "$DEF" --root-dir "$DAT_DIR/$DS_NAME" --output "$PLAN_TSV"
DS_JSON=$("$PACKFS" dataset create \
  --root-dir="$DAT_DIR/$DS_NAME" \
  --name="$DS_NAME" \
  --dataset-db="$DS_DB" \
  --shard-root="$SHARD_DIR" \
  --format="$FORMAT" \
  --compress="$COMPRESS" \
  --shard-max-bytes="$SHARD_MAX_BYTES" \
  --plan-file="$PLAN_TSV")
DS_UID=$(printf '%s' "$DS_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["dataset_uid"])')
SHARD_COUNT=$(printf '%s' "$DS_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["shard_count"])')
echo "  dataset_uid=$DS_UID"
echo "  sqlite=$DS_DB"
echo "  planned_shards=$SHARD_COUNT"
echo "  time=${SECONDS}s"

echo ""
echo ">>> Step 2: shard pack + dataset import-shard"
START=$SECONDS
for seq in $(seq 0 $((SHARD_COUNT - 1))); do
  META="$META_DIR/$seq"
  echo "  [$((seq + 1))/$SHARD_COUNT] seq=$seq"
  "$PACKFS" shard pack --dataset-db="$DS_DB" --dataset-seq="$seq" \
    --metadata-out="$META" >/dev/null
  "$PACKFS" dataset import-shard --dataset-db="$DS_DB" \
    --metadata-dir="$META" >/dev/null
done
echo "  done: $SHARD_COUNT shards   time=${SECONDS}s"

echo ""
echo ">>> Step 3: dataset mark-built"
START=$SECONDS
"$PACKFS" dataset mark-built --dataset-db="$DS_DB"
echo "  time=${SECONDS}s"

echo ""
echo ">>> Step 4: checksum spot-check"
START=$SECONDS
read -r SAMPLE_SUM SAMPLE_PATH <<<"$(
  "$PACKFS" shard path --dataset-db="$DS_DB" --dataset-seq=0 --tsv |
    awk -F'\t' 'NR==2 {print $4, $12}'
)"
DISK_SUM=$(sha256sum "$SAMPLE_PATH" | awk '{print $1}')
if [ "$SAMPLE_SUM" = "$DISK_SUM" ]; then
  echo "  checksum OK: $SAMPLE_PATH   time=${SECONDS}s"
else
  echo "  checksum MISMATCH: $SAMPLE_PATH (db=$SAMPLE_SUM, disk=$DISK_SUM)" >&2
  exit 1
fi

echo ""
echo ">>> Step 5: shard unpack"
START=$SECONDS
"$PACKFS" shard unpack --dataset-db="$DS_DB" --target-root="$UNPACK_DIR"
echo "  time=${SECONDS}s"

orig_count=$(find "$DAT_DIR/$DS_NAME" -type f | wc -l | tr -d ' ')
unpack_count=$(find "$UNPACK_DIR" -type f | wc -l | tr -d ' ')
echo ""
echo "========================================"
echo "  Original files:   $orig_count"
echo "  Unpacked files:   $unpack_count"
if [ "$orig_count" -eq "$unpack_count" ]; then
  echo "  VERIFY:  OK"
else
  echo "  VERIFY:  MISMATCH" >&2
  exit 1
fi

TOTAL_TIME=$(($(date +%s) - START_TOTAL))
echo "  Total time: ${TOTAL_TIME}s"
echo "========================================"
