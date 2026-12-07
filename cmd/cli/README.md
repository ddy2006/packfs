# packfs CLI

> 2026-12 设计：CLI 按数据面/元数据面拆分，`--dataset-db` 缺省 `./dataset.db`。旧命令 `shard make/validate`、`dataset unpack`、`arcset build-data/make-ec/recover` 已移除。完整命令语义见 `docs/design/commands-db.md`。
>
> 对象模型使用 `stripe list/show/pad/ec/validate/recover`、`arcset import-parity/import-recovered`；旧 `shard ec/pad/recover`、`arcset validate/recover`、`arcset import-shard/import-ec` 已移除。

## 代码架构

三层分离：

```
cmd/cli/
├── main.go               # 入口，组装 cobra 命令树
├── root.go               # package main：rootCmd、日志初始化、错误处理
├── dataset/dataset.go    # dataset 元数据面命令
├── arcset/arcset.go      # arcset 元数据面命令
├── shard/shard.go        # 单 shard 数据面命令
├── stripe/stripe.go      # stripe 数据面命令
└── fs/fs.go              # mount、umount、list、fsck
```

```
cmd/cli/<domain>/   →  CLI 适配层：参数解析、调用 internal、格式化输出
internal/<domain>/  →  领域模型 + Store 接口 + 业务逻辑
```

- 每个子包导出 `Command() *cobra.Command`，自行管理 flag 和子命令注册。
- `main.go` 仅做命令树组装，不包含业务逻辑。

## 全局约定

- 数据面命令只读写 shard 文件，不写 SQLite/PG；元数据面命令只写 SQLite/PG，不搬运大文件。
- `--dataset-db` 未指定时使用当前目录的 `./dataset.db`。
- 数据面命令必须有元数据源：dataset 作用域用 `--dataset-db`，arcset 作用域用 `--arcset-id`。
- 元数据存在但数据文件缺失时，`shard path` 返回 `available=false`，`shard verify` 报告 `missing_shard`；`shard pack` / `stripe ec` / `shard copy` 报 `NEED_STAGE` 或数据不可用。
- 同一 arcset 的控制面写操作由 router 串行调用；packfs 不内置 arcset 锁。

## 数据面：shard

```sh
# 打包 dataset 计划中的一个 DATA shard
packfs shard pack --dataset-db=./dataset.db --dataset-seq=0 \
  [--output-dir=DIR] [--metadata-out=DIR] \
  [--io-mode=stream|legacy] [--io-chunk-size=8MiB]

# 对已有 shard 文件做流式 SHA，输出 metadata（不复制）
packfs shard preload --dataset-db=./dataset.db --dataset-seq=0 \
  [--source-path=FILE] [--metadata-out=DIR] [--io-chunk-size=8MiB]

# 解包 DATA shard 为原始文件
packfs shard unpack --dataset-db=./dataset.db [--dataset-seq=N] --target-root=DIR \
  [--io-mode=stream|legacy] [--io-chunk-size=8MiB]

# 生成 EC / PAD；只写文件与元数据
packfs stripe ec --arcset-id=1 [--group=0] --stripe-seq=0 \
  [--ec-chunk-size=8MiB] [--io-mode=stream|legacy] [--metadata-out=DIR]
packfs stripe pad --arcset-id=1 [--group=0] --stripe-seq=0 [--metadata-out=DIR]

# 恢复该 stripe 的全部坏 DATA
packfs stripe recover --arcset-id=1 [--group=0] --stripe-seq=0 \
  [--ec-chunk-size=8MiB] [--io-mode=stream|legacy] [--metadata-out=DIR]

# 查询副本绝对路径 / 可用性
packfs shard path (--dataset-db=./dataset.db | --arcset-id=1) \
  [--dataset-seq=N] [--partition=P] [--stripe-seq=S] [--pos=P] \
  [--json|--tsv] [--require-available]

# 在 POSIX 可见目录间复制；不提供 --move
packfs shard copy (--dataset-db=./dataset.db | --arcset-id=1) \
  (--dataset-seq=N | --partition=P --stripe-seq=S --pos=P) \
  --to-kind=global|node [--to-node=IP] --to-root=DIR \
  [--from-kind=...] [--io-mode=stream|legacy] \
  [--io-chunk-size=8MiB] [--metadata-out=DIR]

# 只读校验
packfs shard verify (--dataset-db=./dataset.db | --arcset-id=1) \
  [--dataset-seq=N] [--group=G] [--stripe-seq=S] [--pos=P] [--checksum] [--json]
```

`shard path` / `shard copy` / `shard verify` 指定 `--arcset-id` 时走 PG；否则按 dataset 作用域使用 `--dataset-db`。

`--io-mode=stream` 是默认值；`legacy` 复现旧实现，用于性能对比。`pack` / `unpack` 的 stream 只影响 bin，tar/iso 保持传统实现。

## dataset 元数据面

```sh
# 只创建计划：t_file + t_shard(planned) + t_segment
packfs dataset create --root-dir=/data/source [--dataset-db=./dataset.db] \
  [--name=astro] [--shard-root=/data/shards] \
  [--format=bin] [--compress=zstd] [--shard-max-bytes=1073741824] \
  [--group-regex=...] [--group-index=1] [--group-size=N] \
  [--shard-sort-regex=...] [--shard-sort-index=...] [--io-mode=stream|legacy]

# 导入 shard pack 的 shards.tsv + replicas.tsv
packfs dataset import-shard [--dataset-db=./dataset.db] --metadata-dir=DIR

# 构建期副本登记/删除
packfs dataset add-replica [--dataset-db=./dataset.db] --metadata-dir=DIR
packfs dataset remove-replica [--dataset-db=./dataset.db] --dataset-seq=N \
  [--kind=...] [--node=IP] [--root=DIR]

# 全部 packed 后置 built 并冻结 SQLite
packfs dataset mark-built [--dataset-db=./dataset.db] [--io-mode=stream|legacy]

# 查询计划 / packed 状态
packfs dataset list-shards [--dataset-db=./dataset.db] [--state=planned|packed]
packfs dataset list [--dataset-dir=DIR] [--name=astro] [--status=built]
```

| 子命令 | 主要参数 |
|--------|----------|
| `create` | `--root-dir`、`--dataset-db`、`--name`、`--shard-root`、`--format`、`--compress`、`--shard-max-bytes`、`--group-regex`、`--group-index`、`--group-size`、`--shard-sort-regex`、`--shard-sort-index`、`--io-mode` |
| `import-shard` | `--dataset-db`、`--metadata-dir` |
| `add-replica` / `remove-replica` | `--dataset-db`、`--metadata-dir` / `--dataset-seq`、`--kind`、`--node`、`--root` |
| `mark-built` | `--dataset-db`、`--io-mode` |
| `list-shards` | `--dataset-db`、`--state` |
| `list` | `--dataset-dir`、`--name`、`--status` |

## arcset 元数据面

```sh
# 定义 arcset（写 PG）
packfs arcset create \
  --name=arc1 --target-root=/data/arc1 \
  --ec=8+4 --groups=1 --layout=raid3 \
  --partition-capacity=18TB

# 注册 dataset 计划；building 状态也可 append
packfs arcset append --id=1 [--dataset-db=./dataset.db] [--dataset-key=KEY]

# 登记 DATA placement（不移动文件）
packfs arcset import-data --id=1 [--dataset-uid=UID] [--dataset-seq=N]

# 导入恢复的 DATA / EC/PAD 元数据
packfs arcset import-recovered --id=1 --metadata-dir=DIR
packfs arcset import-parity --id=1 --metadata-dir=DIR

# 副本登记/删除
packfs arcset add-replica --id=1 --metadata-dir=DIR
packfs arcset remove-replica --id=1 --partition=P --stripe-seq=S --pos=P \
  [--kind=...] [--node=IP] [--root=DIR]

# 条带查询、校验、扩容、导出
packfs stripe list --arcset-id=1 [--group=G] [--state=open|full|ec_ready|stale] [--json]
packfs stripe show --arcset-id=1 [--group=0] --stripe-seq=N [--json]
packfs stripe validate --arcset-id=1 [--group=0] --stripe-seq=N
packfs arcset expand --id=1 --add-groups=N
packfs arcset export --id=1 [--target-root=DIR]
packfs arcset list [--status=completed]
packfs arcset show --id=1
```

| 子命令 | 主要参数 |
|--------|----------|
| `create` | `--name`、`--target-root`、`--ec`、`--groups`、`--layout`、`--partition-width`、`--seq-width`、`--partition-capacity`、`--shard-max-bytes` |
| `append` | `--id`、`--dataset-db`、`--dataset-key` |
| `import-data` | `--id`、`--dataset-uid`、`--dataset-seq` |
| `import-recovered` | `--id`、`--metadata-dir` |
| `import-parity` | `--id`、`--metadata-dir` |
| `add-replica` / `remove-replica` | `--id`、`--metadata-dir` / placement 坐标 |
| `expand` | `--id`、`--add-groups` |
| `export` | `--id`、`--target-root` |
| `list` | `--status`；单个 arcset 的 dataset 用 `show` |
| `show` | `--id` |

## fs

```sh
packfs fs mount --source-root=/data/datasets --mount-point=/mnt/pk
packfs fs mount --dataset-db=/data/datasets/<uid>.db --mount-point=/mnt/pk
packfs fs mount --arcset-id=1 --dataset-db-dir=/data/datasets --mount-point=/mnt/pk

packfs fs list
packfs fs umount --mount-point=/mnt/pk

packfs fs fsck --dataset-db=/data/datasets/<uid>.db [--checksum]
packfs fs fsck --arcset-id=1 [--dataset-db-dir=...] [--checksum] [--ec]
```

- 挂载记录不写数据库；`fs list` / `fs umount` 读取本机 OS 挂载表。
- dataset 挂载不依赖 PostgreSQL；arcset 挂载需要 PG。
- ISO 现有代码保留，但不支持 FUSE 挂载。

WebUI 已拆为独立二进制 `packfs-webui`，不在 CLI 命令树内；启动方式见 `cmd/webui/README.md`。
