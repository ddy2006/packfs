# CLI 手工全流程（examples/astro）

只用 `packfs` CLI，把 `examples/astro` 的 1920 个文件打包成 48 个 DATA shard，再构建 12 个 stripe、24 个 EC shard，完成校验、恢复和导出。

| 项目 | 数量 |
|---|---:|
| 原始文件 | 1920 |
| DATA shard | 48 |
| stripe | 12 |
| EC shard | 24 |
| 总 shard | 72 |

需要 CGO（SQLite）和 Docker（只用于 PostgreSQL）。dataset-only 流程在第 6 步结束。

本示例使用 README 生成的共享 plan，并在 `dataset create` 时通过 `--plan-file` 应用；平台默认命名逻辑不变。

## 0. 前置与目录约定

按 [README.md](README.md) 的“统一数据准备”和“自定义 shard 计划”生成 `$RAW/dat` 与 `$PLAN_TSV`；以下是 CLI 操作。

```sh
cd /path/to/packfs
export REPO="$PWD"
export ASTRO_DATA="$REPO/examples/astro/data"
export RAW="$ASTRO_DATA/raw"
export OUT="$ASTRO_DATA/cli"
export PLAN_TSV="$ASTRO_DATA/plan.tsv"

mkdir -p "$OUT"/{bin,db,shard,meta,unpack,arcset}
```

原始数据统一放在 `$RAW`，共享 plan 为 `$PLAN_TSV`，CLI 产物全部在 `$OUT`。

## 1. 编译 CLI

```sh
CGO_ENABLED=1 go build -o "$OUT/bin/packfs" ./cmd/cli
export PACKFS="$OUT/bin/packfs"
```

## 2. PostgreSQL

dataset-only 可跳过本节。arcset、EC、recover 需要 PostgreSQL。

```sh
docker rm -f packfs-pg-astro-cli >/dev/null 2>&1 || true
docker run -d --name packfs-pg-astro-cli \
  -e POSTGRES_DB=packfs \
  -e POSTGRES_USER=packfs \
  -e POSTGRES_PASSWORD=changeme \
  -p 55433:5432 \
  postgres:18.3 >/dev/null

until docker exec packfs-pg-astro-cli psql -U packfs -d packfs -c 'select 1' >/dev/null 2>&1; do
  sleep 1
done

docker exec -i packfs-pg-astro-cli psql -U packfs -d packfs \
  < "$REPO/build/postgres/arcset_schema.sql"

export PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:55433/packfs?sslmode=disable'
"$PACKFS" db migrate
```

已有 PostgreSQL 时只需设置 `PACKFS_PG_URL`；旧库先执行 `packfs db migrate`。

## 3. 创建 dataset 并应用 plan

使用 README 生成的 `$PLAN_TSV`：

```sh
export DS_DB="$OUT/db/dataset.db"
export SHARD_ROOT="$OUT/shard"
export META_ROOT="$OUT/meta"
export UNPACK_ROOT="$OUT/unpack"

DS_JSON=$("$PACKFS" dataset create \
  --root-dir="$RAW/dat" \
  --name=1177938016 \
  --dataset-db="$DS_DB" \
  --shard-root="$SHARD_ROOT" \
  --format=tar \
  --compress=zstd \
  --shard-max-bytes=10485760 \
  --plan-file="$PLAN_TSV")

export DS_UID=$(printf '%s' "$DS_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["dataset_uid"])')
export SHARD_COUNT=$(printf '%s' "$DS_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["shard_count"])')

echo "uid=$DS_UID shards=$SHARD_COUNT"
# shards=48
```

首个 shard 名应为：

```sh
"$PACKFS" dataset list-shards --dataset-db="$DS_DB" --state=planned |
  python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["logical_path"])'
# 1177940019_1177940058_ch133.tar.zst
```

plan 校验失败时 `dataset create` 整体失败，不会留下半成品 dataset。

## 4. 打包并导入全部 shard

```sh
for seq in $(seq 0 $((SHARD_COUNT - 1))); do
  META="$META_ROOT/$seq"
  "$PACKFS" shard pack \
    --dataset-db="$DS_DB" \
    --dataset-seq="$seq" \
    --metadata-out="$META"
  "$PACKFS" dataset import-shard \
    --dataset-db="$DS_DB" \
    --metadata-dir="$META"
done

"$PACKFS" dataset list-shards --dataset-db="$DS_DB" --state=packed |
  python3 -c 'import json,sys; print(len(json.load(sys.stdin)))'
# 48
```

## 5. mark-built 与 SHA-256 校验

```sh
"$PACKFS" dataset mark-built --dataset-db="$DS_DB"

read -r DB_SUM SHARD_PATH <<<"$(
  "$PACKFS" shard path --dataset-db="$DS_DB" --dataset-seq=0 --tsv |
    awk -F'\t' 'NR==2 {print $4, $12}'
)"
echo "db_sha256=$DB_SUM"
echo "path=$SHARD_PATH"
shasum -a 256 "$SHARD_PATH"
```

两个 SHA-256 应相同。`mark-built` 后 dataset SQLite 变为只读。

## 6. 解包校验

```sh
"$PACKFS" shard unpack \
  --dataset-db="$DS_DB" \
  --target-root="$UNPACK_ROOT"

find "$UNPACK_ROOT" -type f | wc -l
# 1920
```

dataset-only 流程到这里结束。以下步骤需要 PostgreSQL。

## 7. 创建 arcset 并导入 DATA

```sh
export ARC_DIR="$OUT/arcset"

AS_JSON=$("$PACKFS" arcset create \
  --name="astro-cli-$(date +%s)" \
  --target-root="$ARC_DIR" \
  --ec=4+2 \
  --groups=1 \
  --layout=raid3 \
  --partition-capacity=10GB \
  --shard-max-bytes=10485760)

export AS_ID=$(printf '%s' "$AS_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["arcset_id"])')
echo "arcset_id=$AS_ID"

"$PACKFS" arcset append --id="$AS_ID" --dataset-db="$DS_DB"
for seq in $(seq 0 $((SHARD_COUNT - 1))); do
  "$PACKFS" arcset import-data-shard --id="$AS_ID" \
    --dataset-uid="$DS_UID" --dataset-seq="$seq" >/dev/null
done

"$PACKFS" shard path --arcset-id="$AS_ID" --tsv | head
```

`arcset append` 不冻结 dataset；DATA 副本仍指向 `$SHARD_ROOT`。

## 8. 生成 PAD/EC 并导入

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  DIR="$META_ROOT/pad-$g-$s"
  "$PACKFS" stripe pad --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$DIR"
  "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$DIR"
done

"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  DIR="$META_ROOT/ec-$g-$s"
  "$PACKFS" stripe ec --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$DIR"
  "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$DIR"
done
```

本例每个 stripe 都是满的，PAD 数为 0；EC 共 24 个。

## 9. stripe 校验、完成、导出

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  "$PACKFS" stripe validate --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s"
done

"$PACKFS" arcset complete --id="$AS_ID"
"$PACKFS" arcset export --id="$AS_ID" --target-root="$ARC_DIR"
```

`stripe validate` 应输出 `failed=0`；`arcset complete` 输出 `status=completed`；导出生成 `$ARC_DIR/arcset.json`。

## 10. 恢复验证

选一个可用的 DATA 副本并删除：

```sh
LOST_LINE=$(
  "$PACKFS" shard path --arcset-id="$AS_ID" --tsv |
    awk -F'\t' '$2=="DATA" && $11=="true" {print $1"\t"$12; exit}'
)
LOST_PATH=${LOST_LINE%%$'\t'*}
LOST_FILE=${LOST_LINE#*$'\t'}
echo "logical=$LOST_PATH"
echo "file=$LOST_FILE"

rm -f "$LOST_FILE"
```

恢复该 stripe：

```sh
read -r LOST_G LOST_S <<<"$(
  "$PACKFS" shard path --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for sh in json.load(sys.stdin):
    if sh["logical_path"] == sys.argv[1]:
        print(sh.get("group_no", 0), sh.get("stripe_seq", 0))
        break
' "$LOST_PATH"
)"

"$PACKFS" stripe recover --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S" \
  --metadata-out="$META_ROOT/recover"
"$PACKFS" arcset import-recovered --id="$AS_ID" --metadata-dir="$META_ROOT/recover"
```

`import-recovered` 会把该 stripe 的 EC 置为 `stale`，需要重新生成：

```sh
"$PACKFS" stripe ec --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S" \
  --metadata-out="$META_ROOT/recover-ec"
"$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$META_ROOT/recover-ec"

"$PACKFS" stripe validate --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S"
"$PACKFS" arcset complete --id="$AS_ID"
"$PACKFS" arcset export --id="$AS_ID" --target-root="$ARC_DIR"

DB_SUM=$(
  "$PACKFS" shard path --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for sh in json.load(sys.stdin):
    if sh["logical_path"] == sys.argv[1]:
        print(sh["sha256"])
        break
' "$LOST_PATH"
)
test "$DB_SUM" = "$(shasum -a 256 "$ARC_DIR/$LOST_PATH" | awk '{print $1}')" \
  && echo "recover checksum OK"
```

注意：恢复演练删除了 dataset 下的一个物理 DATA shard，恢复副本写到了 `$ARC_DIR/$LOST_PATH`。逻辑 shard 仍是 48 个，但 `$SHARD_ROOT` 下会少一个文件。

## 11. 可选：FUSE 挂载

Linux 上可用；macOS 需要可用的 FUSE 实现。

```sh
mkdir -p "$OUT/mnt" "$OUT/mnt-arcset"

"$PACKFS" fs mount --dataset-db="$DS_DB" --mount-point="$OUT/mnt"
"$PACKFS" fs list
"$PACKFS" fs umount --mount-point="$OUT/mnt"
```

arcset 挂载需要 PostgreSQL：

```sh
"$PACKFS" fs mount --arcset-id="$AS_ID" \
  --dataset-db-dir="$OUT/db" --mount-point="$OUT/mnt-arcset"
"$PACKFS" fs umount --mount-point="$OUT/mnt-arcset"
```

## 12. 清理

```sh
docker rm -f packfs-pg-astro-cli >/dev/null 2>&1 || true
rm -rf "$OUT"
# $RAW 保留，供 Docker/WebUI 复用
```

## 检查点

| 步骤 | 预期 |
|---|---|
| dataset create | 1920 个文件，`shard_count=48`，首个 shard 名为 `1177940019_1177940058_ch133.tar.zst` |
| pack + import | 48 个 `packed` shard |
| mark-built | `status=built`，SQLite 只读 |
| shard path | `available=true`，SHA-256 与文件一致 |
| shard unpack | 1920 个文件 |
| arcset import-data-shard | 48 个 DATA |
| stripe pad | 每个 stripe `pads=0` |
| stripe ec | 12 个 stripe，24 个 EC |
| validate | 每个 stripe `failed=0` |
| complete/export | `status=completed`，生成 `arcset.json` |
| recover | 恢复文件 SHA-256 与元数据一致，重新 EC 后回到 `ec_ready` |

## 常见错误

- `dataset sqlite already contains dataset`：`DS_DB` 指向了已有数据；换路径或删除旧文件。
- `plan file references unknown file`：plan.tsv 的 `file_path` 与 `dataset create` 扫描出的相对路径不一致。
- `plan does not cover file`：有源文件没有出现在 plan.tsv 中。
- `duplicate shard_name`：plan.tsv 中 shard 名重复。
- `relation "t_arcset" does not exist`：新库没有导入 `build/postgres/arcset_schema.sql`，或旧库未执行 `packfs db migrate`。
- `NEED_STAGE`：所需 shard 没有可用副本；先看 `shard path` 的 `available` / `reason`。
