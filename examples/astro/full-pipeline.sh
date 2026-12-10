#!/bin/bash
# astro 全流程验收（数据面/元数据面拆分）
#
#   simulate -> gen-plan.py -> dataset create --plan-file -> shard pack/import -> mark-built
#   -> shard unpack -> arcset create/append/import-data-shard
#   -> stripe pad/import-parity -> stripe ec/import-parity -> per-stripe validate -> complete/export
#   -> stripe recover/import-recovered -> stripe ec/import-parity -> validate -> complete/export
#
# Usage:
#   bash full-pipeline.sh
#   bash full-pipeline.sh --with-ec
#   bash full-pipeline.sh --with-ec --ec=4+2
#   bash full-pipeline.sh --clean
#
# 环境变量:
#   PACKFS_BIN          packfs 二进制（默认 packfs）
#   PACKFS_PG_URL       PostgreSQL DSN（EC 流程必需）
#   DATA_ROOT           输出根目录（默认 ./data；会被清理重建）
#   SOURCE_ROOT         原始数据根目录（默认 DATA_ROOT；与输出分离时配合 SKIP_SIMULATE）
#   SHARD_MAX_BYTES     dataset shard 上限（默认 10MiB）
#   PARTITION_CAPACITY  arcset 单分区容量（默认 10GB）
#   SKIP_SIMULATE       非空则跳过 simulate；此时 SOURCE_ROOT 必须不同于 DATA_ROOT

set -e

WITH_EC=""
EC_CONFIG="4+2"
CLEAN_ONLY=""
DEF_FILE=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --with-ec) WITH_EC=1; shift ;;
    --ec) EC_CONFIG="$2"; WITH_EC=1; shift 2 ;;
    --ec=*) EC_CONFIG="${1#*=}"; WITH_EC=1; shift ;;
    --clean) CLEAN_ONLY=1; shift ;;
    --def) DEF_FILE="$2"; shift 2 ;;
    --def=*) DEF_FILE="${1#*=}"; shift ;;
    -*) echo "Unknown option: $1" >&2; exit 1 ;;
    *) DEF_FILE="$1"; shift ;;
  esac
done

PACKFS="${PACKFS_BIN:-packfs}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
DEF_FILE="${DEF_FILE:-$SCRIPT_DIR/dataset-1.def}"
DATA_ROOT="${DATA_ROOT:-$(pwd)/data}"
SOURCE_ROOT="${SOURCE_ROOT:-$DATA_ROOT}"
DAT_DIR="$SOURCE_ROOT/dat"
SHARD_DIR="$DATA_ROOT/shard"
DB_DIR="$DATA_ROOT/db"
META_DIR="$DATA_ROOT/meta"
UNPACK_DIR="$DATA_ROOT/unpack"
ARC_DIR="$DATA_ROOT/arcset"
DS_DB="$DB_DIR/dataset.db"
PLAN_TSV="$DATA_ROOT/plan.tsv"
SHARD_MAX_BYTES="${SHARD_MAX_BYTES:-10485760}"
PARTITION_CAPACITY="${PARTITION_CAPACITY:-10GB}"

DS_NAME=$(awk '/^  name:/{print $2}' "$DEF_FILE")
FORMAT=$(awk '/^  format:/{print $2}' "$DEF_FILE")
COMPRESS=$(awk '/^  compress:/{print $2}' "$DEF_FILE")
[ -z "$FORMAT" ] && FORMAT=tar

do_clean() {
  rm -rf "$DATA_ROOT"
  echo "cleaned: $DATA_ROOT"
}

if [ -n "$CLEAN_ONLY" ]; then
  do_clean
  exit 0
fi

if [ -n "$WITH_EC" ] && [ -z "$PACKFS_PG_URL" ]; then
  echo "ERROR: PACKFS_PG_URL is required for --with-ec" >&2
  exit 1
fi

if [ -n "$SKIP_SIMULATE" ] && [ "$SOURCE_ROOT" = "$DATA_ROOT" ]; then
  echo "ERROR: SKIP_SIMULATE requires SOURCE_ROOT != DATA_ROOT" >&2
  exit 1
fi

do_clean
mkdir -p "$DAT_DIR" "$SHARD_DIR" "$DB_DIR" "$META_DIR" "$UNPACK_DIR"
[ -n "$WITH_EC" ] && mkdir -p "$ARC_DIR"

START_TOTAL=$(date +%s)

if [ -z "$SKIP_SIMULATE" ]; then
  echo ">>> simulate"
  DATA_ROOT="$SOURCE_ROOT" bash "$SCRIPT_DIR/simulate.sh" "$DEF_FILE"
fi

echo ">>> gen plan"
python3 "$SCRIPT_DIR/gen-plan.py" \
  --def "$DEF_FILE" --root-dir "$DAT_DIR/$DS_NAME" --output "$PLAN_TSV"

echo ">>> dataset create (plan only)"
DS_JSON=$("$PACKFS" dataset create \
  --root-dir="$DAT_DIR/$DS_NAME" --name="$DS_NAME" \
  --dataset-db="$DS_DB" --shard-root="$SHARD_DIR" \
  --format="$FORMAT" --compress="$COMPRESS" \
  --shard-max-bytes="$SHARD_MAX_BYTES" \
  --plan-file="$PLAN_TSV")
DS_UID=$(printf '%s' "$DS_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["dataset_uid"])')
SHARD_COUNT=$(printf '%s' "$DS_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["shard_count"])')
echo "  uid=$DS_UID shards=$SHARD_COUNT"

echo ">>> shard pack + dataset import-shard"
for seq in $(seq 0 $((SHARD_COUNT - 1))); do
  META="$META_DIR/$seq"
  "$PACKFS" shard pack --dataset-db="$DS_DB" --dataset-seq="$seq" \
    --metadata-out="$META" >/dev/null
  "$PACKFS" dataset import-shard --dataset-db="$DS_DB" \
    --metadata-dir="$META" >/dev/null
done
echo "  packed=$SHARD_COUNT"

echo ">>> dataset mark-built"
"$PACKFS" dataset mark-built --dataset-db="$DS_DB"

echo ">>> shard unpack (before arcset import)"
"$PACKFS" shard unpack --dataset-db="$DS_DB" --target-root="$UNPACK_DIR"

orig_count=$(find "$DAT_DIR/$DS_NAME" -type f | wc -l | tr -d ' ')
unpack_count=$(find "$UNPACK_DIR" -type f | wc -l | tr -d ' ')
if [ "$orig_count" -ne "$unpack_count" ]; then
  echo "ERROR: unpack count mismatch ($orig_count != $unpack_count)" >&2
  exit 1
fi
echo "  files=$unpack_count"

if [ -n "$WITH_EC" ]; then
  echo ">>> arcset create"
  AS_JSON=$("$PACKFS" arcset create \
    --name="${DS_NAME}-ec-$(date +%s)" --target-root="$ARC_DIR" \
    --ec="$EC_CONFIG" --groups=1 --layout=raid3 \
    --partition-capacity="$PARTITION_CAPACITY" \
    --shard-max-bytes="$SHARD_MAX_BYTES")
  AS_ID=$(printf '%s' "$AS_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["arcset_id"])')
  echo "  arcset_id=$AS_ID"

  echo ">>> arcset append + import-data-shard"
  "$PACKFS" arcset append --id="$AS_ID" --dataset-db="$DS_DB"
  for seq in $(seq 0 $((SHARD_COUNT - 1))); do
    "$PACKFS" arcset import-data-shard --id="$AS_ID" \
      --dataset-uid="$DS_UID" --dataset-seq="$seq" >/dev/null
  done

  echo ">>> stripe pad + arcset import-parity"
  "$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
    PAD_META="$META_DIR/pad-$g-$s"
    "$PACKFS" stripe pad --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
      --metadata-out="$PAD_META"
    "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$PAD_META"
  done

  echo ">>> stripe ec + arcset import-parity"
  "$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
    EC_META="$META_DIR/ec-$g-$s"
    "$PACKFS" stripe ec --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
      --metadata-out="$EC_META"
    "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$EC_META"
  done

  echo ">>> stripe validate (per stripe)"
  "$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
    "$PACKFS" stripe validate --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s"
  done
  "$PACKFS" arcset complete --id="$AS_ID"
  "$PACKFS" arcset export --id="$AS_ID" --target-root="$ARC_DIR"

  echo ">>> recover test"
  LOST=$(printf '%s' "$(
    "$PACKFS" shard path --arcset-id="$AS_ID" | python3 -c '
import json,sys
for sh in json.load(sys.stdin):
    if sh.get("type") == "DATA":
        print(sh["logical_path"], sh["sha256"], sh.get("group_no", 0), sh.get("stripe_seq", 0))
        break
'
  )")
  read -r LOST_PATH LOST_SUM LOST_G LOST_S <<< "$LOST"
  LOST_FILE=$("$PACKFS" shard path --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
want=sys.argv[1]
for sh in json.load(sys.stdin):
    if sh["logical_path"] != want:
        continue
    for r in sh["replicas"]:
        if r.get("available"):
            print(r["path"])
            break
    break
' "$LOST_PATH")
  if [ -z "$LOST_FILE" ]; then
    echo "ERROR: no available replica for $LOST_PATH" >&2
    exit 1
  fi
  rm -f "$LOST_FILE"

  RECOVER_META="$META_DIR/recover"
  "$PACKFS" stripe recover --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S" \
    --metadata-out="$RECOVER_META"
  "$PACKFS" arcset import-recovered --id="$AS_ID" --metadata-dir="$RECOVER_META"

  NEW_SUM=$(sha256sum "$ARC_DIR/$LOST_PATH" | awk '{print $1}')
  if [ "$LOST_SUM" != "$NEW_SUM" ]; then
    echo "ERROR: recovered checksum mismatch" >&2
    exit 1
  fi
  echo "  recovered=$LOST_PATH"

  echo ">>> stripe ec after recover + arcset import-parity"
  RECOVER_EC_META="$META_DIR/recover-ec-$LOST_G-$LOST_S"
  "$PACKFS" stripe ec --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S" \
    --metadata-out="$RECOVER_EC_META"
  "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$RECOVER_EC_META"

  "$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
    "$PACKFS" stripe validate --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s"
  done
  "$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
bad=[(st["group_no"],st["stripe_seq"],st["state"]) for st in json.load(sys.stdin)["stripes"] if st["state"] != "ec_ready"]
if bad:
    print("ERROR: stripes not ec_ready: %s" % bad, file=sys.stderr)
    sys.exit(1)
'
  "$PACKFS" arcset complete --id="$AS_ID"
  "$PACKFS" arcset export --id="$AS_ID" --target-root="$ARC_DIR"
fi

TOTAL_TIME=$(($(date +%s) - START_TOTAL))
echo "========================================"
echo "  files: $orig_count"
echo "  shards: $SHARD_COUNT"
[ -n "$WITH_EC" ] && echo "  ec: $EC_CONFIG"
echo "  time: ${TOTAL_TIME}s"
echo "  VERIFY: OK"
echo "========================================"
