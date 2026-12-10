# Docker 细粒度全流程（examples/astro，双 dataset）

容器内只依赖 Docker，用 `packfs/cli` 镜像和 `build/cli/scripts` 下的数据面/元数据面脚本，逐条完成两个 dataset 的打包、追加、PAD/EC 和导出；原始数据和 plan 按 README 预先生成。**不使用 `pipeline.sh` 或 `full-pipeline.sh` 一次性执行。**

流程先完成 dataset1 的 PAD/EC 并置为 `completed`，再追加 dataset2，验证边界 stripe 的 PAD 被替换、EC 变为 `stale`，最后重新生成 PAD/EC。

| 项目 | 数量 |
|---|---:|
| dataset | 2（`1177938016`、`1371581520`） |
| 原始文件 | 3840 |
| DATA shard | 96 |
| stripe | 20 |
| EC shard | 40 |
| PAD shard | 4 |

## 0. 前置与目录约定

按 [README.md](README.md) 的“统一数据准备”和“自定义 shard 计划”在宿主机生成 `$RAW/dat`、`$PLAN1`、`$PLAN2`。

```sh
cd /path/to/packfs
export REPO="$PWD"
export ASTRO_DATA="$REPO/examples/astro/data"
export RAW="$ASTRO_DATA/raw"
export WORK="$ASTRO_DATA/docker"
export PLAN1="$ASTRO_DATA/plan-1177938016.tsv"
export PLAN2="$ASTRO_DATA/plan-1371581520.tsv"

mkdir -p "$WORK"
```

容器内外使用相同绝对路径：原始数据、plan 和输出目录都按宿主机路径挂载，dataset 元数据里的 `shard_root` 才能被后续容器步骤解析。

## 1. 构建 CLI 镜像

```sh
DOCKER_BUILDKIT=1 docker build -f "$REPO/build/cli/Dockerfile" -t packfs/cli:latest "$REPO"
docker image inspect packfs/cli:latest >/dev/null
```

镜像包含 `packfs` 二进制、`jq` 和 `build/cli/scripts`。修改脚本后需要重新构建镜像。

## 2. PostgreSQL

```sh
docker rm -f packfs-pg-astro-docker >/dev/null 2>&1 || true
docker run -d --name packfs-pg-astro-docker \
  -e POSTGRES_DB=packfs \
  -e POSTGRES_USER=packfs \
  -e POSTGRES_PASSWORD=changeme \
  -p 55434:5432 \
  postgres:18.3 >/dev/null

until docker exec packfs-pg-astro-docker psql -U packfs -d packfs -c 'select 1' >/dev/null 2>&1; do
  sleep 1
done

docker exec -i packfs-pg-astro-docker psql -U packfs -d packfs \
  < "$REPO/build/postgres/arcset_schema.sql"
```

已有 PostgreSQL 时不要重复导入 schema；旧库先执行 `packfs db migrate`。

## 3. 启动脚本容器

用交互式 bash 进入镜像，后续命令都在容器内执行：

```sh
docker run --rm -it --name packfs-astro-two \
  --add-host=host.docker.internal:host-gateway \
  -v "$RAW/dat:$RAW/dat:ro" \
  -v "$WORK:$WORK" \
  -v "$PLAN1:$PLAN1:ro" \
  -v "$PLAN2:$PLAN2:ro" \
  -e RAW="$RAW" \
  -e WORK="$WORK" \
  -e PLAN1="$PLAN1" \
  -e PLAN2="$PLAN2" \
  -e PACKFS_PG_URL='postgres://packfs:changeme@host.docker.internal:55434/packfs?sslmode=disable' \
  -w "$WORK" \
  --entrypoint bash \
  packfs/cli:latest
```

进入容器后设置共用参数：

```sh
export PACKFS_SHARD_MAX_BYTES=10485760
export PACKFS_PARTITION_CAPACITY=10GB
```

`PACKFS_SOURCE_ROOT` 指向单个 dataset 目录（不是 `$RAW/dat` 父目录），在每个 dataset 阶段分别设置。`PACKFS_WORK_ROOT` 按阶段切换：两个 dataset 各自使用独立目录，避免 result 文件和 metadata 目录互相覆盖；arcset 使用第三个目录。

## 4. dataset 1：细粒度脚本

```sh
export PACKFS_WORK_ROOT="$WORK/ds1"
export PACKFS_SOURCE_ROOT="$RAW/dat/1177938016"

meta-dataset-create.sh \
  --name=1177938016 \
  --format=tar \
  --compress=zstd \
  --plan-file="$PLAN1"

data-dataset-pack.sh \
  --dataset-result "$WORK/ds1/results/dataset-create.result"

meta-dataset-import.sh \
  --result "$WORK/ds1/results/dataset-pack.result"

meta-dataset-mark-built.sh \
  --result "$WORK/ds1/results/dataset-pack.result"

data-dataset-unpack.sh

find "$WORK/ds1/unpack" -type f | wc -l
# 1920
```

`dataset create` 的结果文件同时记录 `dataset_uid`、`shard_count` 和 `dataset_db`：

```sh
DS1_UID=$(awk -F '\t' '$1=="dataset_uid"{print $2}' \
  "$WORK/ds1/results/dataset-create.result")
DS1_SHARDS=$(awk -F '\t' '$1=="shard_count"{print $2}' \
  "$WORK/ds1/results/dataset-create.result")

echo "uid=$DS1_UID shards=$DS1_SHARDS"
# shards=48
```

只解一个 shard：

```sh
PACKFS_UNPACK_ROOT="$WORK/ds1/unpack-one" \
  data-dataset-unpack.sh --dataset-seq=0

find "$WORK/ds1/unpack-one" -type f | wc -l
# 40
```

## 5. 创建 arcset，追加 dataset 1

```sh
export PACKFS_WORK_ROOT="$WORK/arc"
export PACKFS_ARC_ROOT="$WORK/arcset"
export PACKFS_EC=5+2

meta-arcset-create.sh \
  --name="astro-two-$(date +%s)" \
  --groups=1 \
  --layout=raid3

AS_ID=$(awk -F '\t' '$1=="arcset_id"{print $2}' \
  "$WORK/arc/results/arcset-create.result")
echo "arcset_id=$AS_ID"

meta-arcset-append.sh --id="$AS_ID" \
  --dataset-result="$WORK/ds1/results/dataset-create.result"

for seq in $(seq 0 $((DS1_SHARDS - 1))); do
  meta-arcset-import-data.sh --id="$AS_ID" \
    --dataset-uid="$DS1_UID" --dataset-seq="$seq" >/dev/null
done

packfs arcset show --id="$AS_ID"
```

预期关键行：

```text
EC: k=5 m=2  Groups: 1  Partitions: 7
Shards: DATA=48 EC=0 PAD=0
Stripes: total=10 data_complete=9 ec_complete=0
Datasets (1):
  order=0 ... name=1177938016 ...
```

`48 = 9×5 + 3`：前 9 个 stripe 已满，第 10 个 stripe（`stripe_seq=9`）只有 3 个 DATA。

## 6. dataset 1：逐 stripe 生成 PAD

```sh
while read -r g s; do
  DIR="$WORK/arc/meta/pad-$g-$s"
  PACKFS_GROUP="$g" PACKFS_STRIPE_SEQ="$s" PACKFS_PAD_META_DIR="$DIR" \
    data-arcset-pad.sh --id="$AS_ID"
  meta-arcset-import-ec.sh --id="$AS_ID" \
    --result="$WORK/arc/results/arcset-pad.result"
done < <(packfs stripe list --arcset-id="$AS_ID" --json |
  jq -r '.stripes[] | "\(.group_no) \(.stripe_seq)"')
```

只有边界 stripe 会产生 2 个 PAD：

```sh
packfs stripe list --arcset-id="$AS_ID" --json | jq -c \
  '.stripes[] | select(.pad_count > 0)'
# {"group_no":0,"stripe_seq":9,...,"data_count":3,"pad_count":2,...}
```

## 7. dataset 1：逐 stripe 生成 EC

```sh
while read -r g s; do
  DIR="$WORK/arc/meta/ec-$g-$s"
  PACKFS_GROUP="$g" PACKFS_STRIPE_SEQ="$s" PACKFS_EC_META_DIR="$DIR" \
    data-arcset-ec.sh --id="$AS_ID"
  meta-arcset-import-ec.sh --id="$AS_ID" \
    --result="$WORK/arc/results/arcset-ec.result"
done < <(packfs stripe list --arcset-id="$AS_ID" --json |
  jq -r '.stripes[] | "\(.group_no) \(.stripe_seq)"')
```

预期：

```sh
packfs arcset show --id="$AS_ID"
```

```text
Shards: DATA=48 EC=20 PAD=2
Stripes: total=10 data_complete=9 ec_complete=10
```

边界 stripe 的布局：

```sh
packfs stripe show --arcset-id="$AS_ID" --group=0 --stripe-seq=9
```

应看到 3 个 DATA、2 个 PAD、2 个 EC，`state=ec_ready`。

## 8. dataset 1：校验并置为 completed

```sh
meta-arcset-validate.sh --id="$AS_ID"

packfs arcset complete --id="$AS_ID"
packfs arcset show --id="$AS_ID"
```

`complete` 后状态为 `completed`，此时 arcset 只有 dataset 1，`DATA=48 EC=20 PAD=2`。

## 9. dataset 2：重复同样的脚本

```sh
export PACKFS_WORK_ROOT="$WORK/ds2"
export PACKFS_SOURCE_ROOT="$RAW/dat/1371581520"

meta-dataset-create.sh \
  --name=1371581520 \
  --format=tar \
  --compress=zstd \
  --plan-file="$PLAN2"

data-dataset-pack.sh \
  --dataset-result "$WORK/ds2/results/dataset-create.result"

meta-dataset-import.sh \
  --result "$WORK/ds2/results/dataset-pack.result"

meta-dataset-mark-built.sh \
  --result "$WORK/ds2/results/dataset-pack.result"

data-dataset-unpack.sh

find "$WORK/ds2/unpack" -type f | wc -l
# 1920

DS2_UID=$(awk -F '\t' '$1=="dataset_uid"{print $2}' \
  "$WORK/ds2/results/dataset-create.result")
DS2_SHARDS=$(awk -F '\t' '$1=="shard_count"{print $2}' \
  "$WORK/ds2/results/dataset-create.result")
```

## 10. 追加 dataset 2，替换边界 PAD

```sh
export PACKFS_WORK_ROOT="$WORK/arc"

meta-arcset-append.sh --id="$AS_ID" \
  --dataset-result="$WORK/ds2/results/dataset-create.result"

for seq in $(seq 0 $((DS2_SHARDS - 1))); do
  meta-arcset-import-data.sh --id="$AS_ID" \
    --dataset-uid="$DS2_UID" --dataset-seq="$seq" >/dev/null
done

packfs arcset show --id="$AS_ID"
```

`arcset append` 把已 `completed` 的 arcset 重新置为 `building`。dataset 2 的前两个 shard 对应 `global_order=48,49`，填入 `stripe_seq=9` 的 `pos=3,4`，替换原来的 2 个 PAD。

预期关键行：

```text
Shards: DATA=96 EC=18 PAD=0
Stripes: total=20 data_complete=19 ec_complete=9
Datasets (2):
  order=0 ... name=1177938016 ...
  order=1 ... name=1371581520 ...
```

边界 stripe 的中间状态：

```sh
packfs stripe show --arcset-id="$AS_ID" --group=0 --stripe-seq=9
```

应看到 5 个 DATA、0 个 PAD、0 个 EC，`ec_state=stale state=stale`。旧 EC 已删除，需要重新生成。

## 11. 重新生成全部 PAD

```sh
while read -r g s; do
  DIR="$WORK/arc/meta/pad-$g-$s"
  PACKFS_GROUP="$g" PACKFS_STRIPE_SEQ="$s" PACKFS_PAD_META_DIR="$DIR" \
    data-arcset-pad.sh --id="$AS_ID"
  meta-arcset-import-ec.sh --id="$AS_ID" \
    --result="$WORK/arc/results/arcset-pad.result"
done < <(packfs stripe list --arcset-id="$AS_ID" --json |
  jq -r '.stripes[] | "\(.group_no) \(.stripe_seq)"')

packfs stripe list --arcset-id="$AS_ID" --json | jq -c \
  '.stripes[] | select(.pad_count > 0)'
# {"group_no":0,"stripe_seq":19,...,"data_count":1,"pad_count":4,...}
```

`stripe_seq=9` 已满，不再产生 PAD；只有新的边界 stripe `stripe_seq=19` 产生 4 个 PAD。

## 12. 重新生成全部 EC

```sh
while read -r g s; do
  DIR="$WORK/arc/meta/ec-$g-$s"
  PACKFS_GROUP="$g" PACKFS_STRIPE_SEQ="$s" PACKFS_EC_META_DIR="$DIR" \
    data-arcset-ec.sh --id="$AS_ID"
  meta-arcset-import-ec.sh --id="$AS_ID" \
    --result="$WORK/arc/results/arcset-ec.result"
done < <(packfs stripe list --arcset-id="$AS_ID" --json |
  jq -r '.stripes[] | "\(.group_no) \(.stripe_seq)"')

packfs arcset show --id="$AS_ID"
```

```text
Shards: DATA=96 EC=40 PAD=4
Stripes: total=20 data_complete=19 ec_complete=20
```

边界 stripe `stripe_seq=9` 回到 5 DATA + 2 EC 的 `ec_ready`；最后一个 stripe 为 1 DATA + 4 PAD + 2 EC。

## 13. 校验、完成、导出

```sh
meta-arcset-validate.sh --id="$AS_ID"

packfs arcset complete --id="$AS_ID"
meta-arcset-export.sh --id="$AS_ID"
```

`meta-arcset-validate.sh` 会逐 stripe 执行 `stripe validate`，任一失败即退出。`meta-arcset-export.sh` 默认把 `arcset.json` 写到 `$PACKFS_ARC_ROOT`，本例为 `$WORK/arcset/arcset.json`。

## 14. 清理

退出容器：

```sh
exit
```

然后在宿主机执行：

```sh
docker rm -f packfs-pg-astro-docker >/dev/null 2>&1 || true
rm -rf "$WORK"
# $RAW 和两份 plan 保留
```

## 检查点

| 步骤 | 预期 |
|---|---|
| `meta-dataset-create.sh` × 2 | 各 48 个 planned shard，result 中有 `dataset_uid` |
| `data-dataset-pack.sh` × 2 | 各 48 个 metadata 目录 |
| `meta-dataset-import.sh` × 2 | 各 48 个 packed shard |
| `meta-dataset-mark-built.sh` × 2 | `status=built`，SQLite 只读 |
| `data-dataset-unpack.sh` | 各 1920 个文件；单 shard 为 40 个 |
| dataset 1 append/import | 48 个 DATA，10 个 stripe |
| dataset 1 PAD/EC | `DATA=48 EC=20 PAD=2`，`stripe_seq=9` 为 3 DATA + 2 PAD |
| dataset 1 complete | `status=completed` |
| dataset 2 append/import | `DATA=96`，`stripe_seq=9` 变为 5 DATA，EC stale |
| 追加后中间态 | `DATA=96 EC=18 PAD=0`，`ec_complete=9` |
| 重新 PAD | 仅 `stripe_seq=19` 产生 4 个 PAD |
| 重新 EC | 20 个 stripe，40 个 EC；`stripe_seq=9` 回到 `ec_ready` |
| `meta-arcset-validate.sh` | 所有 stripe 通过 |
| `arcset complete` | `status=completed` |
| `meta-arcset-export.sh` | 生成 `arcset.json` |

## 常见错误

- `PACKFS_PG_URL` 连接失败：容器内不能用 `127.0.0.1` 指向宿主机；确认使用 `host.docker.internal`，Linux 需要 `--add-host`。
- `relation "t_arcset" does not exist`：PostgreSQL 没有导入 schema；新库导入 `build/postgres/arcset_schema.sql`，旧库执行 `packfs db migrate`。
- `dataset directory not found`：`PACKFS_SOURCE_ROOT` 应指向单个 dataset 目录，例如 `$RAW/dat/1177938016`，不是父目录 `$RAW/dat`。
- `open plan file: no such file`：plan 没有按相同绝对路径挂载进容器。
- `mark-built` / `validate` 找不到 shard：`PACKFS_WORK_ROOT` 在容器内外必须一致，或至少后续步骤使用同一容器路径。
- `scripts not found`：镜像里是构建时复制的脚本；重新执行上面的 `docker build` 命令。
- `shard size exceeds shard_max_bytes`：`PACKFS_SHARD_MAX_BYTES` 必须与 dataset/arcset 的 `shard_max_bytes` 一致。
