# packfs CLI 容器

`build/cli` 把 `packfs` CLI 编进容器，并在镜像里提供数据面 / 元数据面脚本。构建阶段编译 Go 代码，运行阶段只保留二进制、`jq` 和脚本。

> 命令使用 `stripe list/show/pad/ec/validate/recover`、`arcset import-parity/import-recovered`。

## 构建

```sh
cd build/cli
make build           # packfs/cli:latest 与 packfs/cli:0.1.0
make rebuild         # 不使用缓存
make shell           # 进入容器 bash
make push
```

构建上下文是仓库根 `../..`；`Dockerfile` 使用 `golang:1.27.2` 编译 `cmd/cli`，CGO 打开以支持 SQLite。

## 运行约定

容器内外使用相同的绝对路径。脚本默认工作目录是 `/work`，数据集元数据保存的是绝对 `shard_root`，路径不一致会导致 `mark-built`、`validate` 找不到 shard。

```sh
WORK=/srv/packfs-work
docker run --rm -it \
  -v "$WORK:$WORK" \
  -e PACKFS_WORK_ROOT="$WORK" \
  -e PACKFS_PG_URL='postgres://packfs:changeme@127.0.0.1:5432/packfs?sslmode=disable' \
  -w "$WORK" \
  packfs/cli:latest packfs --help
```

也可以直接调用镜像里的脚本：

```sh
docker run --rm -v "$WORK:$WORK" -w "$WORK" \
  -e PACKFS_WORK_ROOT="$WORK" \
  -e PACKFS_PG_URL="$PACKFS_PG_URL" \
  packfs/cli:latest data-dataset-pack.sh
```

`/work` 下的默认目录：

| 变量 | 默认值 | 用途 |
|------|--------|------|
| `PACKFS_SOURCE_ROOT` | `/work/source` | `dataset create` 扫描的源目录 |
| `PACKFS_DATASET_DB` | `/work/dataset/dataset.db` | dataset SQLite |
| `PACKFS_SHARD_ROOT` | `/work/dataset/shard` | DATA shard 输出 |
| `PACKFS_UNPACK_ROOT` | `/work/unpack` | `shard unpack` 输出 |
| `PACKFS_META_ROOT` | `/work/meta` | 数据面元数据片段 |
| `PACKFS_ARC_ROOT` | `/work/arcset` | arcset 文件目录 |
| `PACKFS_RESULT_ROOT` | `/work/results` | 结果文件目录 |
| `PACKFS_SHARD_MAX_BYTES` | `1073741824` | dataset/arcset 共用的 shard 大小上界 |
| `PACKFS_PARTITION_CAPACITY` | `10GB` | arcset 单分区容量 |
| `PACKFS_EC` | `8+4` | arcset EC 参数 |

PostgreSQL 通过 `PACKFS_PG_URL` 配置，arcset 相关脚本必须设置。

## 结果文件约定

数据面脚本不写 SQLite/PG，只生成 shard 文件和 `shards.tsv` / `replicas.tsv`。脚本同时写一个 TAB 分隔的结果文件，供元数据面按文件名消费：

```text
# packfs result v1
dataset_db	/work/dataset/dataset.db
shard_count	48
metadata_dir	/work/meta/dataset-pack/0
metadata_dir	/work/meta/dataset-pack/1
...
```

默认结果文件：

| 脚本 | 结果文件 |
|------|----------|
| `meta-dataset-create.sh` | `$PACKFS_RESULT_ROOT/dataset-create.result` |
| `data-dataset-pack.sh` | `$PACKFS_RESULT_ROOT/dataset-pack.result` |
| `meta-arcset-create.sh` | `$PACKFS_RESULT_ROOT/arcset-create.result` |
| `data-arcset-pad.sh` | `$PACKFS_RESULT_ROOT/arcset-pad.result` |
| `data-arcset-ec.sh` | `$PACKFS_RESULT_ROOT/arcset-ec.result` |
| `data-arcset-recover.sh` | `$PACKFS_RESULT_ROOT/arcset-recover.result` |

需要消费数据面产物的元数据面脚本使用 `--result FILE` 或 `--dataset-result FILE` 读取结果文件，不重新扫描 shard 或推导路径。

## 脚本交互关系

跨脚本交换优先使用文件路径和结果文件名；共享路径由 `common.sh` 从 `PACKFS_WORK_ROOT` 派生，SQLite/PG 只承载已入库的元数据。

```text
meta-dataset-create.sh
  └─ dataset-create.result ──> data-dataset-pack.sh
                                  └─ dataset-pack.result ──> meta-dataset-import.sh
                                                          └─> meta-dataset-mark-built.sh
                                                          └─> meta-arcset-append.sh

meta-dataset-import.sh ──> dataset SQLite ──> meta-dataset-mark-built.sh
                                          └─> data-dataset-unpack.sh

meta-arcset-create.sh / meta-arcset-append.sh / meta-arcset-import-data.sh
meta-arcset-import-ec.sh / meta-arcset-import-recovered.sh
  └─> PostgreSQL ──> data-arcset-pad.sh / data-arcset-ec.sh / data-arcset-recover.sh
                 └─> meta-arcset-validate.sh / meta-arcset-export.sh

meta-arcset-create.sh
  └─ arcset-create.result ──> data-arcset-pad.sh
                          ├─> data-arcset-ec.sh
                          ├─> data-arcset-recover.sh
                          ├─> meta-arcset-append.sh
                          ├─> meta-arcset-import-data.sh
                          ├─> meta-arcset-validate.sh
                          └─> meta-arcset-export.sh

data-arcset-pad.sh ──> arcset-pad.result ──> meta-arcset-import-ec.sh
data-arcset-ec.sh  ──> arcset-ec.result  ──> meta-arcset-import-ec.sh
data-arcset-recover.sh ──> arcset-recover.result ──> meta-arcset-import-recovered.sh

meta-arcset-validate.sh ── 读取 PG + arcset 目录中的实际 shard 文件
meta-arcset-export.sh   ── 读取 PG，写出 $PACKFS_ARC_ROOT/arcset.json
```

文件级交互表：

| 生产者 | 产物 | 消费者 | 传递内容 |
|--------|------|--------|----------|
| `meta-dataset-create.sh` | `dataset-create.result` | `data-dataset-pack.sh --dataset-result` | `dataset_db`、`dataset_uid`、`shard_count`、`shard_root` |
| `data-dataset-pack.sh` | `dataset-pack.result` | `meta-dataset-import.sh --result` | `dataset_db`、每个 `metadata_dir` |
| `data-dataset-pack.sh` | `dataset-pack.result` | `meta-dataset-mark-built.sh --result` | `dataset_db` |
| `data-dataset-pack.sh` | `dataset-pack.result` | `meta-arcset-append.sh --dataset-result` | `dataset_db` |
| `meta-arcset-create.sh` | `arcset-create.result` | 所有 arcset 数据面/元数据面脚本 | `arcset_id`、`target_root`、`ec` |
| `data-arcset-pad.sh` | `arcset-pad.result` | `meta-arcset-import-ec.sh --result` | `arcset_id`、`metadata_dir`（PAD） |
| `data-arcset-ec.sh` | `arcset-ec.result` | `meta-arcset-import-ec.sh --result` | `arcset_id`、`metadata_dir`（EC） |
| `data-arcset-recover.sh` | `arcset-recover.result` | `meta-arcset-import-recovered.sh --result` | `arcset_id`、`metadata_dir`（DATA） |

其他依赖不是文件交换，而是数据库/存储状态：

| 脚本 | 额外输入 |
|------|----------|
| `meta-dataset-import.sh` | 写入 dataset SQLite |
| `meta-dataset-mark-built.sh` | 读取并冻结 dataset SQLite |
| `meta-arcset-append.sh` / `meta-arcset-import-data.sh` | PG 中的 arcset 与 dataset relation |
| `data-arcset-pad.sh` / `data-arcset-ec.sh` / `data-arcset-recover.sh` | PG placement + 实际 shard 文件 |
| `meta-arcset-validate.sh` | PG + dataset shard 文件 |
| `meta-arcset-export.sh` | PG，输出 `arcset.json` |

## 数据面脚本

| 脚本 | 对应命令 | 说明 |
|------|----------|------|
| `data-dataset-pack.sh` | `shard pack` | 逐个打包计划中的 DATA shard；可接 `--dataset-result`，输出 metadata dir 列表 |
| `data-dataset-unpack.sh` | `shard unpack` | 解包 dataset；可用 extra args 传 `--dataset-seq=N` |
| `data-arcset-pad.sh` | `stripe pad` | 为一个 stripe 生成 PAD；需 `PACKFS_GROUP` / `PACKFS_STRIPE_SEQ` |
| `data-arcset-ec.sh` | `stripe ec` | 为一个完整 stripe 生成全部 EC；需 `PACKFS_GROUP` / `PACKFS_STRIPE_SEQ` |
| `data-arcset-recover.sh` | `stripe recover` | 重建一个 stripe 的坏 DATA；需 `PACKFS_GROUP` / `PACKFS_STRIPE_SEQ` |

数据面脚本通过环境变量选择 stripe，例如：

```sh
PACKFS_GROUP=0 PACKFS_STRIPE_SEQ=0 data-arcset-ec.sh --id=1
data-dataset-unpack.sh --dataset-seq=0
```

需要改变元数据输出目录时使用 `PACKFS_PAD_META_DIR` / `PACKFS_EC_META_DIR` / `PACKFS_RECOVER_META_DIR`；不要额外传 `--metadata-out`，否则结果文件记录的目录会与实际输出不一致。

## 元数据面脚本

| 脚本 | 对应命令 | 输入 |
|------|----------|------|
| `meta-dataset-create.sh` | `dataset create` | 源目录；写 `dataset-create.result` |
| `meta-dataset-import.sh` | `dataset import-shard` | `--result dataset-pack.result` |
| `meta-dataset-mark-built.sh` | `dataset mark-built` | `--result dataset-pack.result`，或 dataset SQLite |
| `meta-arcset-create.sh` | `arcset create` | 写 `arcset-create.result` |
| `meta-arcset-append.sh` | `arcset append` | `--id` 或 `arcset-create.result`；`--dataset-result dataset-pack.result` |
| `meta-arcset-import-data.sh` | `arcset import-data-shard` | `--id` 或 `arcset-create.result`；`--dataset-uid`、`--dataset-seq` |
| `meta-arcset-import-ec.sh` | `arcset import-parity` | `--result arcset-pad.result` / `arcset-ec.result`；脚本名暂保留 |
| `meta-arcset-import-recovered.sh` | `arcset import-recovered` / `import-parity` | `--result arcset-recover.result`，按 TSV 列数选择命令（13 列为 DATA，11 列为 EC/PAD） |
| `meta-arcset-validate.sh` | `stripe validate` | 按 `stripe list` 循环校验每个 stripe |
| `meta-arcset-export.sh` | `arcset export` | `PACKFS_EXPORT_ROOT` 默认 `$PACKFS_ARC_ROOT` |

`arcset` 脚本的 ID 解析顺序：`--id`、`PACKFS_ARCSET_ID`、`$PACKFS_RESULT_ROOT/arcset-create.result`。

## 完整流程

`pipeline.sh` 串起 dataset -> DATA -> arcset -> PAD/EC -> validate -> complete -> export，并按 `stripe list` 循环处理每个 stripe：

```sh
mkdir -p /srv/packfs-work/source
# 把源文件放到 /srv/packfs-work/source 下

docker run --rm -v /srv/packfs-work:/srv/packfs-work \
  -w /srv/packfs-work \
  -e PACKFS_WORK_ROOT=/srv/packfs-work \
  -e PACKFS_PG_URL="$PACKFS_PG_URL" \
  packfs/cli:latest pipeline.sh
```

对应手工顺序（`RESULT_ROOT` / `ARC_ROOT` 未设置时由 `PACKFS_WORK_ROOT` 派生）：

```sh
export PACKFS_WORK_ROOT="${PACKFS_WORK_ROOT:-/work}"
RESULT_ROOT="${PACKFS_RESULT_ROOT:-$PACKFS_WORK_ROOT/results}"
ARC_ROOT="${PACKFS_ARC_ROOT:-$PACKFS_WORK_ROOT/arcset}"

meta-dataset-create.sh
data-dataset-pack.sh --dataset-result "$RESULT_ROOT/dataset-create.result"
meta-dataset-import.sh --result "$RESULT_ROOT/dataset-pack.result"
meta-dataset-mark-built.sh --result "$RESULT_ROOT/dataset-pack.result"
data-dataset-unpack.sh

meta-arcset-create.sh --name=my-arcset --target-root="$ARC_ROOT"
meta-arcset-append.sh --dataset-result "$RESULT_ROOT/dataset-pack.result"
dataset_uid="$(result_get "$RESULT_ROOT/dataset-create.result" dataset_uid)"
shard_count="$(result_get "$RESULT_ROOT/dataset-pack.result" shard_count)"
for seq in $(seq 0 $((shard_count - 1))); do
  meta-arcset-import-data.sh --dataset-uid="$dataset_uid" --dataset-seq="$seq"
done
data-arcset-pad.sh
meta-arcset-import-ec.sh --result "$RESULT_ROOT/arcset-pad.result"
data-arcset-ec.sh
meta-arcset-import-ec.sh --result "$RESULT_ROOT/arcset-ec.result"
meta-arcset-validate.sh
packfs arcset complete --id="$arcset_id"
meta-arcset-export.sh
```

也可以省略 `--result`，元数据面脚本会使用默认结果文件名；显式传文件名便于在容器外保存和审计中间结果。

## 注意

- `pipeline.sh` 不会清理已有 dataset SQLite；重复执行前换目录或删除 `$PACKFS_WORK_ROOT/dataset`。
- `shard pack` 每次重新生成输出；`dataset import-shard` 会拒绝与已 packed checksum 不一致的记录。
- `arcset import-parity` 只登记元数据，不做文件内容校验；`stripe validate` 负责 DATA/PAD 的 checksum 和条带检查。
- 镜像不包含 FUSE 运行时；在容器内使用 `packfs fs mount` 需要额外挂载 `/dev/fuse` 并授予相应权限。
