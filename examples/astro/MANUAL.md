# CLI 手工全流程（examples/astro，双 dataset）

只用 `packfs` CLI，把两个 dataset 各 1920 个文件打成 48 个 DATA shard，再加入同一个 `5+2` arcset，补齐 PAD、生成 40 个 EC shard，最后校验、完成并导出。

| 项目 | 数量 |
|---|---:|
| dataset | 2（`1177938016`、`1371581520`） |
| 原始文件 | 3840 |
| DATA shard | 96 |
| stripe | 20 |
| EC shard | 40 |
| PAD shard | 4 |

需要 CGO（SQLite）、Docker（只用于 PostgreSQL）和 `b3sum`（checksum 校验；Docker 镜像内已安装）。

本示例使用 README 生成的两份共享 plan，并在两次 `dataset create` 时分别通过 `--plan-file` 应用；平台默认命名逻辑不变。

流程先完成 dataset1 的 PAD/EC 并置为 `completed`，再追加 dataset2，验证边界 stripe 的 PAD 被替换、EC 变为 `stale`，最后重新生成 PAD/EC。

## 0. 前置与目录约定

按 [README.md](README.md) 的“统一数据准备”和“自定义 shard 计划”生成 `$RAW/dat`、`$PLAN1`、`$PLAN2`；以下是 CLI 操作。

```sh
cd /path/to/packfs
export REPO="$PWD"
export ASTRO_DATA="$REPO/examples/astro/data"
export RAW="$ASTRO_DATA/raw"
export OUT="$ASTRO_DATA/cli"
export BIN="$ASTRO_DATA/bin"
export PLAN1="$ASTRO_DATA/plan-1177938016.tsv"
export PLAN2="$ASTRO_DATA/plan-1371581520.tsv"

mkdir -p "$BIN" \
  "$OUT/ds1"/{db,shard,meta,unpack} \
  "$OUT/ds2"/{db,shard,meta,unpack} \
  "$OUT/arcset" "$OUT/meta"
```

原始数据统一放在 `$RAW/dat`；`dataset create --root-dir` 指向单个 dataset 目录（如 `$RAW/dat/1177938016`），不是父目录。CLI 产物全部在 `$OUT`。

## 1. 编译 CLI

```sh
CGO_ENABLED=1 go build -o "$BIN/packfs" ./cmd/cli
export PACKFS="$BIN/packfs"
```

## 2. PostgreSQL

arcset、EC、PAD 需要 PostgreSQL。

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

## 3. dataset 1：创建、打包、mark-built、unpack

```sh
D1_DB="$OUT/ds1/db/dataset.db"
D1_SHARD="$OUT/ds1/shard"
D1_META="$OUT/ds1/meta"
D1_UNPACK="$OUT/ds1/unpack"

DS1_JSON=$("$PACKFS" dataset create \
  --root-dir="$RAW/dat/1177938016" \
  --name=1177938016 \
  --dataset-db="$D1_DB" \
  --shard-root="$D1_SHARD" \
  --format=tar \
  --compress=zstd \
  --shard-max-bytes=10485760 \
  --plan-file="$PLAN1")

export DS1_UID=$(printf '%s' "$DS1_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["dataset_uid"])')
export DS1_COUNT=$(printf '%s' "$DS1_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["shard_count"])')

echo "uid=$DS1_UID shards=$DS1_COUNT"
# shards=48
```

首个 shard 名应为：

```sh
"$PACKFS" dataset list-shards --dataset-db="$D1_DB" --state=planned |
  python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["logical_path"])'
# 1177940019_1177940058_ch133.tar.zst
```

打包并导入全部 shard：

```sh
for seq in $(seq 0 $((DS1_COUNT - 1))); do
  META="$D1_META/$seq"
  "$PACKFS" shard pack \
    --dataset-db="$D1_DB" \
    --dataset-seq="$seq" \
    --metadata-out="$META" >/dev/null
  "$PACKFS" dataset import-shard \
    --dataset-db="$D1_DB" \
    --metadata-dir="$META" >/dev/null
done

"$PACKFS" dataset list-shards --dataset-db="$D1_DB" --state=packed |
  python3 -c 'import json,sys; print(len(json.load(sys.stdin)))'
# 48
```

mark-built 并抽查 BLAKE3 checksum：

```sh
"$PACKFS" dataset mark-built --dataset-db="$D1_DB"

read -r DB_SUM SHARD_PATH <<<"$(
  "$PACKFS" shard path --dataset-db="$D1_DB" --dataset-seq=0 --tsv |
    awk -F'\t' 'NR==2 {print $4, $12}'
)"
echo "db_checksum=$DB_SUM"
b3sum "$SHARD_PATH"
```

两个 BLAKE3 checksum 应相同。`mark-built` 后 dataset SQLite 变为只读。

解包整个 dataset：

```sh
"$PACKFS" shard unpack \
  --dataset-db="$D1_DB" \
  --target-root="$D1_UNPACK"

find "$D1_UNPACK" -type f | wc -l
# 1920
```

`shard unpack` 也可以只解一个 shard：

```sh
"$PACKFS" shard unpack \
  --dataset-db="$D1_DB" \
  --target-root="$OUT/ds1/unpack-one" \
  --dataset-seq=0

find "$OUT/ds1/unpack-one" -type f | wc -l
# 40
```

不传 `--dataset-seq` 时按整个 dataset 解包；传 `N` 时只解 `dataset_seq=N` 的 shard。

## 4. 创建 arcset，追加 dataset 1

```sh
AS_JSON=$("$PACKFS" arcset create \
  --name="astro-two-$(date +%s)" \
  --target-root="$OUT/arcset" \
  --ec=5+2 \
  --groups=1 \
  --layout=raid3 \
  --partition-capacity=10GB \
  --shard-max-bytes=10485760)

export AS_ID=$(printf '%s' "$AS_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["arcset_id"])')
echo "arcset_id=$AS_ID"

"$PACKFS" arcset append --id="$AS_ID" --dataset-db="$D1_DB"

for seq in $(seq 0 $((DS1_COUNT - 1))); do
  "$PACKFS" arcset import-data-shard --id="$AS_ID" \
    --dataset-uid="$DS1_UID" --dataset-seq="$seq" >/dev/null
done
```

此时只有 dataset 1 的 48 个 DATA：

```sh
"$PACKFS" arcset show --id="$AS_ID"
```

预期关键行：

```text
EC: k=5 m=2  Groups: 1  Partitions: 7
Shards: DATA=48 EC=0 PAD=0  Used=...
Stripes: total=10 data_complete=9 ec_complete=0
Datasets (1):
  order=0 ... name=1177938016 ...
```

`48 = 9×5 + 3`：前 9 个 stripe 已满，第 10 个 stripe（`stripe_seq=9`）只有 3 个 DATA。

## 5. dataset 1：生成 PAD 并导入

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  DIR="$OUT/meta/pad-$g-$s"
  "$PACKFS" stripe pad --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$DIR"
  "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$DIR"
done
```

只有边界 stripe 产生 PAD：

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    if st["pad_count"]:
        print(st)
'
# group_no=0 stripe_seq=9 ... data_count=3 pad_count=2 ...
```

## 6. dataset 1：生成 EC 并导入

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  DIR="$OUT/meta/ec-$g-$s"
  "$PACKFS" stripe ec --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$DIR"
  "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$DIR"
done

"$PACKFS" arcset show --id="$AS_ID"
```

预期关键行：

```text
Shards: DATA=48 EC=20 PAD=2
Stripes: total=10 data_complete=9 ec_complete=10
```

边界 stripe 的布局：

```sh
"$PACKFS" stripe show --arcset-id="$AS_ID" --group=0 --stripe-seq=9
```

应看到 3 个 DATA、2 个 PAD、2 个 EC，`state=ec_ready`。

## 7. dataset 1：校验并置为 completed

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  "$PACKFS" stripe validate --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s"
done

"$PACKFS" arcset complete --id="$AS_ID"
"$PACKFS" arcset show --id="$AS_ID"
```

`complete` 的 JSON 中 `status` 应为 `completed`，此时 arcset 只有 dataset 1，`DATA=48 EC=20 PAD=2`。

## 8. dataset 2：构建独立的 dataset

```sh
D2_DB="$OUT/ds2/db/dataset.db"
D2_SHARD="$OUT/ds2/shard"
D2_META="$OUT/ds2/meta"
D2_UNPACK="$OUT/ds2/unpack"

DS2_JSON=$("$PACKFS" dataset create \
  --root-dir="$RAW/dat/1371581520" \
  --name=1371581520 \
  --dataset-db="$D2_DB" \
  --shard-root="$D2_SHARD" \
  --format=tar \
  --compress=zstd \
  --shard-max-bytes=10485760 \
  --plan-file="$PLAN2")

export DS2_UID=$(printf '%s' "$DS2_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["dataset_uid"])')
export DS2_COUNT=$(printf '%s' "$DS2_JSON" | python3 -c \
  'import json,sys; print(json.load(sys.stdin)["shard_count"])')

echo "uid=$DS2_UID shards=$DS2_COUNT"
# shards=48

for seq in $(seq 0 $((DS2_COUNT - 1))); do
  META="$D2_META/$seq"
  "$PACKFS" shard pack \
    --dataset-db="$D2_DB" \
    --dataset-seq="$seq" \
    --metadata-out="$META" >/dev/null
  "$PACKFS" dataset import-shard \
    --dataset-db="$D2_DB" \
    --metadata-dir="$META" >/dev/null
done

"$PACKFS" dataset mark-built --dataset-db="$D2_DB"

"$PACKFS" shard unpack \
  --dataset-db="$D2_DB" \
  --target-root="$D2_UNPACK"

find "$D2_UNPACK" -type f | wc -l
# 1920
```

首个 shard 名为 `1371581520_1371581559_ch133.tar.zst`。

## 9. 追加 dataset 2，替换边界 PAD

```sh
"$PACKFS" arcset append --id="$AS_ID" --dataset-db="$D2_DB"

for seq in $(seq 0 $((DS2_COUNT - 1))); do
  "$PACKFS" arcset import-data-shard --id="$AS_ID" \
    --dataset-uid="$DS2_UID" --dataset-seq="$seq" >/dev/null
done
```

`arcset append` 会把已 `completed` 的 arcset 重新置为 `building`。dataset 2 的前两个 shard 对应 `global_order=48,49`，正好填入 `stripe_seq=9` 的 `pos=3,4`，替换原来的 2 个 PAD。

```sh
"$PACKFS" arcset show --id="$AS_ID"
```

预期关键行：

```text
Shards: DATA=96 EC=18 PAD=0  Used=...
Stripes: total=20 data_complete=19 ec_complete=9
Datasets (2):
  order=0 ... name=1177938016 ...
  order=1 ... name=1371581520 ...
```

边界 stripe 的中间状态：

```sh
"$PACKFS" stripe show --arcset-id="$AS_ID" --group=0 --stripe-seq=9
```

应看到 5 个 DATA、0 个 PAD、0 个 EC，`ec_state=stale state=stale`。原来的 2 个 PAD 已被替换，旧 EC 已删除，需要重新生成。

## 10. 重新生成全部 PAD

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  DIR="$OUT/meta/pad-$g-$s"
  "$PACKFS" stripe pad --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$DIR"
  "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$DIR"
done
```

此时 `stripe_seq=9` 已满，不再产生 PAD；只有新的边界 stripe `stripe_seq=19` 产生 4 个 PAD：

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    if st["pad_count"]:
        print(st)
'
# group_no=0 stripe_seq=19 ... data_count=1 pad_count=4 ...
```

## 11. 重新生成全部 EC

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  DIR="$OUT/meta/ec-$g-$s"
  "$PACKFS" stripe ec --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$DIR"
  "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$DIR"
done

"$PACKFS" arcset show --id="$AS_ID"
```

预期关键行：

```text
Shards: DATA=96 EC=40 PAD=4
Stripes: total=20 data_complete=19 ec_complete=20
```

边界 stripe：

```sh
"$PACKFS" stripe show --arcset-id="$AS_ID" --group=0 --stripe-seq=9
```

应看到 5 个 DATA、0 个 PAD、2 个 EC，`state=ec_ready`。

最后一个 stripe：

```sh
"$PACKFS" stripe show --arcset-id="$AS_ID" --group=0 --stripe-seq=19
```

应看到 1 个 DATA、4 个 PAD、2 个 EC，`state=ec_ready`。

## 12. 校验、完成、导出

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  "$PACKFS" stripe validate --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s"
done

"$PACKFS" arcset complete --id="$AS_ID"
"$PACKFS" arcset export --id="$AS_ID" --target-root="$OUT/arcset"
```

`stripe validate` 的 JSON 中 `failed` 应为 0；`arcset complete` 的 JSON 中 `status` 为 `completed`；导出生成 `$OUT/arcset/arcset.json`。

## 13. 清理

```sh
docker rm -f packfs-pg-astro-cli >/dev/null 2>&1 || true
rm -rf "$OUT"
# $RAW 和两份 plan 保留，供 Docker/WebUI 复用
```

## 检查点

| 步骤 | 预期 |
|---|---|
| dataset create × 2 | 各 1920 个文件，`shard_count=48` |
| pack + import × 2 | 各 48 个 `packed` shard |
| mark-built × 2 | `status=built`，SQLite 只读 |
| shard path | `available=true`，BLAKE3 checksum 与文件一致 |
| shard unpack | 各 1920 个文件；单 shard 为 40 个 |
| dataset 1 append/import | 48 个 DATA，10 个 stripe |
| dataset 1 PAD/EC | `DATA=48 EC=20 PAD=2`，`stripe_seq=9` 为 3 DATA + 2 PAD |
| dataset 1 complete | `status=completed` |
| dataset 2 append/import | `DATA=96`，`stripe_seq=9` 变为 5 DATA，EC stale |
| 追加后中间态 | `DATA=96 EC=18 PAD=0`，`ec_complete=9` |
| 重新 PAD | 仅 `stripe_seq=19` 产生 4 个 PAD |
| 重新 EC | 20 个 stripe，40 个 EC；`stripe_seq=9` 回到 `ec_ready` |
| validate | 每个 stripe 的 JSON `failed` 为 0 |
| complete/export | JSON `status=completed`，生成 `arcset.json` |

## 常见错误

- `dataset sqlite already contains dataset`：`D1_DB` 或 `D2_DB` 指向了已有数据；换路径或删除旧文件。
- `plan file references unknown file`：plan 的 `file_path` 与对应 dataset 扫描出的相对路径不一致。
- `plan does not cover file`：有源文件没有出现在该 dataset 的 plan 中。
- `duplicate shard_name`：plan 中 shard 名重复。
- `relation "t_arcset" does not exist`：新库没有导入 `build/postgres/arcset_schema.sql`，或旧库未执行 `packfs db migrate`。
- `NEED_STAGE`：所需 shard 没有可用副本；先看 `shard path` 的 `available` / `reason`。
- `arcset capacity exceeded`：`global_order` 超出 `groups × k × stripes_per_group`；本示例 96 个 DATA 远小于容量，出现时检查 arcset 参数。
