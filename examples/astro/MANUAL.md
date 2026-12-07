# astro 手工操作手册（新 CLI）

本文不使用封装脚本，按步骤直接调用 `packfs` 命令，便于观察每一步的输入、输出和数据库状态。

> 命令使用 `stripe list/show/pad/ec/validate/recover`、`arcset import-parity/import-recovered`。

对应脚本：
- `pack-serial.sh`：dataset 计划、pack/import、mark-built、unpack。
- `full-pipeline.sh`：在 dataset 基础上增加 arcset、EC、validate、export、recover。

## 0. 准备

```sh
cd /path/to/packfs
CGO_ENABLED=1 go build -o /tmp/packfs-bin ./cmd/cli
export PACKFS=/tmp/packfs-bin

# 单独的工作目录，避免覆盖仓库中的 examples/astro/data
export WORK=/tmp/packfs-astro-manual
rm -rf "$WORK"
mkdir -p "$WORK/db" "$WORK/shard" "$WORK/meta" "$WORK/unpack"
```

> **bio 上注意**：`/usr/bin/go` 是 1.16，不能满足 `go.mod` 的 1.27.2；使用：
>
> ```sh
> GOTOOLCHAIN=go1.27.2 CGO_ENABLED=1 /usr/local/go/bin/go build -o /tmp/packfs-bin ./cmd/cli
> ```
>
> 不要输出到 `/tmp/packfs`，那在 bio 上是仓库目录。

生成仿真数据（1920 个文件，24 channel × 80 时间片）：

```sh
cd examples/astro
DATA_ROOT="$WORK" bash simulate.sh dataset.def
```

检查：

```sh
find "$WORK/dat/1177938016" -type f | wc -l    # 1920
du -sh "$WORK/dat/1177938016"
```

## 1. dataset 计划

```sh
export DS_DB="$WORK/db/dataset.db"

DS_JSON=$("$PACKFS" dataset create \
  --root-dir="$WORK/dat" \
  --name=1177938016 \
  --dataset-db="$DS_DB" \
  --shard-root="$WORK/shard" \
  --format=tar \
  --compress=zstd \
  --shard-max-bytes=10485760 \
  --group-regex='ch([0-9]+)' \
  --group-index=1 \
  --group-size=40)

echo "$DS_JSON"

export DS_UID=$(printf '%s' "$DS_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["dataset_uid"])')
export SHARD_COUNT=$(printf '%s' "$DS_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["shard_count"])')
echo "uid=$DS_UID shards=$SHARD_COUNT"
```

预期：
- `shard_count=48`
- `$DS_DB` 为 `building` 状态
- `$WORK/shard/` 还没有 shard 文件

查看计划：

```sh
"$PACKFS" dataset list-shards --dataset-db="$DS_DB" --state=planned | head
```

预期每个 shard 为：

```json
{"file_size":0,"logical_path":"0000.tar","seq":0,"sha256":"","state":"planned"}
```

## 2. 打包并导入第一个 shard

```sh
"$PACKFS" shard pack \
  --dataset-db="$DS_DB" \
  --dataset-seq=0 \
  --metadata-out="$WORK/meta/0"

cat "$WORK/meta/0/shards.tsv"
cat "$WORK/meta/0/replicas.tsv"

"$PACKFS" dataset import-shard \
  --dataset-db="$DS_DB" \
  --metadata-dir="$WORK/meta/0"
```

查看状态：

```sh
"$PACKFS" dataset list-shards --dataset-db="$DS_DB" --state=packed
"$PACKFS" shard path --dataset-db="$DS_DB" --dataset-seq=0 --tsv
```

预期：
- 生成 `$WORK/shard/0000.tar`
- `dataset list-shards --state=packed` 出现 seq=0
- `shard path` 的 `available=true`

## 3. 打包并导入剩余 shard

对每个 seq 重复同样的 3 条命令。下面的循环只是重复手工命令，不封装业务逻辑：

```sh
for seq in $(seq 1 $((SHARD_COUNT - 1))); do
  META="$WORK/meta/$seq"

  "$PACKFS" shard pack \
    --dataset-db="$DS_DB" \
    --dataset-seq="$seq" \
    --metadata-out="$META"

  "$PACKFS" dataset import-shard \
    --dataset-db="$DS_DB" \
    --metadata-dir="$META"
done
```

检查：

```sh
"$PACKFS" dataset list-shards --dataset-db="$DS_DB" --state=packed | wc -l
ls "$WORK/shard" | head
ls "$WORK/shard" | wc -l
```

预期：48 个 packed shard，`$WORK/shard/` 下 48 个 `.tar` 文件。

## 4. mark-built 与冻结

```sh
"$PACKFS" dataset mark-built --dataset-db="$DS_DB"

ls -l "$DS_DB"
"$PACKFS" dataset list-shards --dataset-db="$DS_DB" | wc -l
```

预期：
- 输出 `status=built`、`shard_count=48`
- `$DS_DB` 权限变为 `-r--r--r--`
- 再执行 `dataset import-shard` 应失败（SQLite 已冻结）

## 5. 校验 shard 路径与 checksum

```sh
"$PACKFS" shard path --dataset-db="$DS_DB" --dataset-seq=0 --tsv
```

取第一行副本路径并手工校验：

```sh
read -r DB_SUM SHARD_PATH <<<"$(
  "$PACKFS" shard path --dataset-db="$DS_DB" --dataset-seq=0 --tsv |
    awk -F'\t' 'NR==2 {print $4, $12}'
)"
echo "db_sha256=$DB_SUM"
echo "path=$SHARD_PATH"
shasum -a 256 "$SHARD_PATH"
```

预期两个 SHA-256 相同。

## 6. 解包校验

```sh
"$PACKFS" shard unpack \
  --dataset-db="$DS_DB" \
  --target-root="$WORK/unpack"

find "$WORK/unpack" -type f | wc -l
find "$WORK/dat/1177938016" -type f | wc -l
```

预期两边都是 1920。

## 7. PostgreSQL 与 schema

如果已有可用 PostgreSQL，跳过启动容器，直接设置 `PACKFS_PG_URL`。本文用临时容器：

```sh
PG_PORT="${PG_PORT:-55432}"

docker rm -f packfs-pg-manual >/dev/null 2>&1 || true
docker run -d --name packfs-pg-manual \
  -e POSTGRES_PASSWORD=pass \
  -e POSTGRES_USER=packfs \
  -e POSTGRES_DB=packfs \
  -p "$PG_PORT:5432" \
  postgres:18.3 >/dev/null

until docker exec packfs-pg-manual pg_isready -U packfs -d packfs >/dev/null 2>&1; do
  sleep 1
done

# 在仓库根目录执行
docker exec -i packfs-pg-manual psql -U packfs -d packfs \
  < build/postgres/arcset_schema.sql

export PACKFS_PG_URL="postgres://packfs:pass@127.0.0.1:${PG_PORT}/packfs?sslmode=disable"
```

> **bio 上注意**：已有 `packfs-pg` 占用 `55432`。用 `PG_PORT=55433 bash` 前先导出 `PG_PORT=55433`，或直接复用已有容器：
>
> ```sh
> export PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:55432/packfs?sslmode=disable'
> ```
>
> 复用容器时不要重复执行 `build/postgres/arcset_schema.sql`；旧库升级执行 `packfs db migrate`。

## 8. arcset 定义、append、import-data

```sh
ARC_DIR="$WORK/arcset"
mkdir -p "$ARC_DIR"

AS_JSON=$("$PACKFS" arcset create \
  --name="astro-manual-$(date +%s)" \
  --target-root="$ARC_DIR" \
  --ec=4+2 \
  --groups=1 \
  --layout=raid3 \
  --partition-capacity=10GB \
  --shard-max-bytes=10485760)

echo "$AS_JSON"
export AS_ID=$(printf '%s' "$AS_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["arcset_id"])')
```

append 与导入 DATA placement：

```sh
"$PACKFS" arcset append --id="$AS_ID" --dataset-db="$DS_DB"
"$PACKFS" arcset import-data --id="$AS_ID"
```

检查：

```sh
"$PACKFS" shard path --arcset-id="$AS_ID" --tsv | head
```

预期：
- `arcset append` 不冻结 `$DS_DB`
- DATA 副本仍指向 `$WORK/shard/0000.tar` 等 dataset 文件
- `logical_path` 形如 `00/000D-ds<key>-0000.tar`

## 9. PAD

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  dir="$WORK/meta/pad-$g-$s"
  "$PACKFS" stripe pad --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$dir"
  "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$dir"
done
```

本例 48 个 DATA、k=4，正好 12 个完整 stripe，预期每个 stripe `pads=0`、`imported=0`。

## 10. EC

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  dir="$WORK/meta/ec-$g-$s"
  "$PACKFS" stripe ec --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s" \
    --metadata-out="$dir"
  cat "$dir/shards.tsv"
  cat "$dir/replicas.tsv"
  "$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$dir"
done
```

预期：
- 生成 24 个 EC shard（12 stripe × m=2）
- `shards.tsv` 中 `type=EC`
- `imported=24`
- EC 文件位于 `$ARC_DIR/<partition>/<seq>E.tar.zst`

## 11. validate

```sh
"$PACKFS" stripe list --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for st in json.load(sys.stdin)["stripes"]:
    print(st["group_no"], st["stripe_seq"])
' | while read -r g s; do
  "$PACKFS" stripe validate --arcset-id="$AS_ID" --group="$g" --stripe-seq="$s"
done
```

完成并导出：

```sh
"$PACKFS" arcset complete --id="$AS_ID"
"$PACKFS" arcset export --id="$AS_ID" --target-root="$ARC_DIR"
```

预期：
- 每个 stripe 输出 `failed=0` 和 `failures=[]`
- 不读取 EC；`validate` 不改变 arcset 的 `status`/`health`
- `arcset complete` 只检查元数据，输出 `status=completed`
- `arcset export` 生成 `$ARC_DIR/arcset.json`，可重复执行

## 12. 副本查询与 fsck

```sh
"$PACKFS" shard path --arcset-id="$AS_ID" --tsv | head -20

"$PACKFS" fs fsck \
  --arcset-id="$AS_ID" \
  --checksum \
  --ec \
  --json
```

预期 fsck 输出 `"ok": true`、`"issues": []`。

## 13. recover 手工验收

先从 `shard path` 中选一个可用的 DATA 副本：

```sh
LOST_LINE=$(
  "$PACKFS" shard path --arcset-id="$AS_ID" --tsv |
    awk -F'\t' '$2=="DATA" && $11=="true" {print $1"\t"$12; exit}'
)
LOST_PATH=${LOST_LINE%%$'\t'*}
LOST_FILE=${LOST_LINE#*$'\t'}
echo "logical=$LOST_PATH"
echo "file=$LOST_FILE"
```

删除该副本，模拟数据丢失：

```sh
rm -f "$LOST_FILE"
"$PACKFS" shard path --arcset-id="$AS_ID" --json |
  python3 -c 'import json,sys; d=json.load(sys.stdin); print([r for s in d if s["logical_path"]==sys.argv[1] for r in s["replicas"]])' "$LOST_PATH"
```

执行恢复（数据面）：

```sh
read -r LOST_G LOST_S <<< "$("$PACKFS" shard path --arcset-id="$AS_ID" --json | python3 -c '
import json,sys
for sh in json.load(sys.stdin):
    if sh["logical_path"] == sys.argv[1]:
        print(sh.get("group_no", 0), sh.get("stripe_seq", 0))
        break
' "$LOST_PATH")"

"$PACKFS" stripe recover --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S" \
  --metadata-out="$WORK/meta/recover"

cat "$WORK/meta/recover/shards.tsv"
cat "$WORK/meta/recover/replicas.tsv"
```

导入恢复结果（元数据面）：

```sh
"$PACKFS" arcset import-recovered \
  --id="$AS_ID" \
  --metadata-dir="$WORK/meta/recover"

# import-recovered 会删除该 stripe 的旧 EC 并置 stale，需要重新生成 EC。
"$PACKFS" stripe ec --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S" \
  --metadata-out="$WORK/meta/recover-ec"
"$PACKFS" arcset import-parity --id="$AS_ID" --metadata-dir="$WORK/meta/recover-ec"

"$PACKFS" stripe validate --arcset-id="$AS_ID" --group="$LOST_G" --stripe-seq="$LOST_S"

"$PACKFS" arcset complete --id="$AS_ID"
"$PACKFS" arcset export --id="$AS_ID" --target-root="$ARC_DIR"
```

手工校验恢复后的文件：

```sh
shasum -a 256 "$ARC_DIR/$LOST_PATH"
```

预期：
- `stripe recover` 输出 `type=DATA` 和原 SHA-256
- `arcset import-recovered` 输出 `imported=1`
- `stripe ec` 重新生成 m 个 EC；`arcset import-parity` 后该 stripe 回到 `ec_ready`
- validate 通过
- 恢复文件位于 `$ARC_DIR/$LOST_PATH`
- 最终 `arcset export` 仍包含 72 个 shard

## 14. 可选：FUSE 挂载

```sh
# arcset 挂载需要 PG
PACKFS_PG_URL="$PACKFS_PG_URL" \
  "$PACKFS" fs mount \
  --arcset-id="$AS_ID" \
  --dataset-db-dir="$WORK/db" \
  --mount-point="$WORK/mnt"

"$PACKFS" fs list
ls "$WORK/mnt"
"$PACKFS" fs umount --mount-point="$WORK/mnt"
```

macOS 上若 osxfuse 不可用，可跳过此步；Linux FUSE3（如 bio）已实测可挂载、读取和卸载。

## 15. 清理

```sh
docker rm -f packfs-pg-manual >/dev/null 2>&1 || true
rm -rf "$WORK"
```

## 检查点汇总

| 步骤 | 预期 |
|------|------|
| dataset create | `shard_count=48`，状态 `building` |
| pack + import | 48 个 `packed` shard |
| mark-built | `status=built`，SQLite 变只读 |
| shard path | `available=true`，SHA-256 与文件一致 |
| shard unpack | 1920 个文件 |
| arcset append | 不冻结 dataset |
| arcset import-data | `imported=48` |
| stripe pad | 每个 stripe `pads=0`（本例 stripe 已满） |
| stripe ec | 12 个 stripe，共 24 个 EC shard |
| arcset import-parity | `imported=24` |
| validate | 每个 stripe `failed=0`；不改变 status/health |
| arcset complete | `status=completed` |
| export | 生成 `arcset.json` |
| fsck | `ok=true` |
| recover | 恢复文件 SHA-256 与原记录一致 |
| recover 后 stripe ec | 重新生成 EC，stripe 回到 `ec_ready` |

## 常见错误

- `relation "t_arcset" does not exist`：新库没有导入 `build/postgres/arcset_schema.sql`，或已有库未执行 `packfs db migrate`。
- `dataset sqlite already contains dataset`：`--dataset-db` 指向了已有计划；换新路径或删除旧库。
- `shard N is planned, want packed`：还有 shard 未执行 `shard pack` + `dataset import-shard`。
- `NEED_STAGE`：所需 shard 没有可用副本，先看 `shard path` 的 `available` / `reason`。
