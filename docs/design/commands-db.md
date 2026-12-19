# 命令与 DB 字段

> 状态：2026-12-07 目标设计。命令按四类对象重新分层：`dataset` / `arcset` 是控制面，`shard` / `stripe` 是数据面。对象模型、状态和 `t_stripe` 见 [objects.md](objects.md)。
> 已实现：`t_stripe` 一等对象、`stripe` 数据面命令和 `arcset import-*` 控制面命令。
> 目录、规范路径、副本与定位见 [shard-location.md](shard-location.md)；arcset 生命周期、容量与 EC 状态机见 [arcset-lifecycle.md](arcset-lifecycle.md)；DDL 最终以 `build/sqlite/dataset_schema.sql`、`build/postgres/arcset_schema.sql` 为准。
> 旧命令不保留，不考虑兼容性。

## 0. 通用规则

- **四类对象**：`arcset 1─N stripe 1─N shard`；arcset 只直接引用 stripe，stripe 拥有 shard。
- **控制面**：`dataset` / `arcset`，只写 SQLite/PG，不在命令内部搬运大文件；消费数据面的元数据片段，幂等入库。
- **数据面**：`shard` / `stripe`，执行 shard 文件 I/O 或只读查询，输出 TSV/JSON；可以只读 SQLite/PG 定位，但不写元数据。
- **`--dataset-db` 缺省**：未指定且未设置 store root 时使用当前目录的 `./dataset.db`；`dataset create` 在 `PACKFS_STORE_ROOT`/`--store-root` 下使用 `$STORE_ROOT/datasets/<dataset_key>/dataset.db`。
- **`stripe` 作用域**：所有 `stripe` 命令使用 `--arcset-id`；除 `stripe list` 外，`--group` 缺省 0，`--stripe-seq` 必填，一次只处理一个 stripe。
- **双作用域命令**：`shard verify` / `shard path` / `shard copy` 指定 `--arcset-id` 时走 PG；否则按 dataset 作用域使用 `--dataset-db`。
- **元数据在、数据文件不在**：`shard path` / `dataset list-shards` 可以返回记录并标记 `available=false`；`shard pack` / `stripe ec` / `shard copy` 在真正读数据时报 `NEED_STAGE` 或数据不可用。
- **控制面串行**：同一 stripe 的元数据写操作按 stripe 串行；不同 stripe 可以并行。dataset SQLite 单写者。
- **无跨库事务**：dataset SQLite 与 PG 分层写入，操作必须幂等，失败可重试。
- **数据库维护**：`packfs db migrate` 应用 PostgreSQL schema 迁移，输出当前 `schema_version`；不属于四类对象命令。

## 1. 命令总览

### 数据面：`packfs shard`

| 命令 | 作用域 | 必须的元数据 | 作用 |
|------|--------|--------------|------|
| `shard pack` | dataset DATA | `--dataset-db` | 打包一个 DATA shard，输出 shard 文件和元数据 |
| `shard preload` | dataset DATA | `--dataset-db` | 对已有 shard 文件流式 checksum，输出元数据 |
| `shard unpack` | dataset DATA | `--dataset-db` | 解包 DATA shard 为原始文件 |
| `shard verify` | 两者 | `--dataset-db` 或 `--arcset-id` | 检查副本可用性；arcset 作用域支持 `--group` / `--stripe-seq` / `--pos`，可选 BLAKE3 checksum 校验 |
| `shard path` | 两者 | `--dataset-db` 或 `--arcset-id` | 查询副本路径、大小、checksum、可用性 |
| `shard copy` | 两者 | `--dataset-db` 或 `--arcset-id` | 在 POSIX 可见目录间复制 shard；不提供 `--move` |

### 数据面：`packfs stripe`

| 命令 | 作用域 | 必须的元数据 | 作用 |
|------|--------|--------------|------|
| `stripe list` | arcset | `--arcset-id` | 只读列出 stripe、计数和派生状态 |
| `stripe show` | arcset | `--arcset-id` | 只读展示一个 stripe 的完整位置布局 |
| `stripe pad` | arcset | `--arcset-id` | 为一个 stripe 的缺失 DATA 位置生成 0 字节 PAD |
| `stripe ec` | arcset | `--arcset-id` | 为一个 stripe 一次生成全部 m 个 EC |
| `stripe validate` | arcset | `--arcset-id` | 校验一个 stripe 的 DATA/PAD，不读 EC |
| `stripe recover` | arcset | `--arcset-id` | 重建一个 stripe 的全部坏 DATA |

### 控制面：`packfs dataset`

| 命令 | 作用 |
|------|------|
| `dataset create` | 创建 SQLite，扫描文件，写 `t_file` + `t_shard(planned)` + `t_segment`；可用 `--plan-file` 应用外部计划；不打包；配置 PG 时登记 dataset/shard 摘要 |
| `dataset import-shard` | 消费 `shard pack` 结果，更新 packed 状态和构建期 dataset 副本；配置 PG 时增量更新 shard 摘要 |
| `dataset add-replica` / `remove-replica` | 构建期副本登记/删除 |
| `dataset mark-built` | 检查全部 packed、存在性和大小，清空构建期副本，置 `built`，冻结 SQLite；配置 PG 时同步最终摘要 |
| `dataset register` | 登记或刷新单个 dataset 的 PG 摘要（历史数据补登记） |
| `dataset sync` | 扫描目录，批量补登记 dataset 摘要 |
| `dataset touch-access` | 更新 dataset 级 `last_access_at`，供 packfs 直接访问和 exastore 等外部调用 |
| `dataset read-file` | 按 dataset 文件路径流式读取单文件内容（复用 FUSE 索引与定位） |
| `dataset list-shards` | 只读查询计划/packed 状态 |
| `dataset list` | 扫描 dataset 目录，列出现有 dataset |

### 控制面：`packfs arcset`

| 命令 | 作用 |
|------|------|
| `arcset create` | 定义 arcset |
| `arcset append` | 注册 dataset 计划；不构建、不冻结 |
| `arcset import-data-shard` | 登记一个 packed DATA shard 的 placement；创建 stripe |
| `arcset import-recovered` | 消费 `stripe recover` 的 DATA 元数据，更新已有 DATA 行 |
| `arcset import-parity` | 消费 `stripe ec` / `stripe pad` 结果，登记 EC/PAD 行；仅临时/额外副本写入 PG |
| `arcset add-replica` / `remove-replica` | 临时/额外副本登记/删除（跳过规范默认路径） |
| `arcset release-disk` | 释放已上带校验后的磁盘副本（删除 global/node 副本文件与 PG 副本记录，不触碰 object 副本） |
| `arcset complete` | 检查 stripe/shard 布局、清空 PG 副本后置 `completed`；不读 shard、不改 health |
| `arcset expand` | 显式增加分区组 |
| `arcset export` / `list` / `show` | 只读查询与导出；`list` 只列 arcset，`show` 查看单个 arcset |

### 已移除命令

- `shard ec` / `shard pad`：改为 `stripe ec` / `stripe pad`。
- `shard recover`：DATA 恢复改为 `stripe recover`；EC 修复改为 `stripe ec`。
- `arcset validate` / `arcset recover`：改为 `stripe validate` / `stripe recover`。
- `arcset import-shard`：普通 DATA 用 `arcset import-data-shard`，恢复 DATA 用 `arcset import-recovered`。
- `arcset import-ec`：改名 `arcset import-parity`，同时接收 EC 和 PAD。
- `arcset list --id`：与 `arcset show` 重复，删除该模式。
- `shard copy --move`：删除；复制完成后由外部 `rm` 处理源文件。
- 更早移除的 `shard make`、`shard validate`、`dataset unpack`、`arcset build-data`、`arcset make-ec` 不恢复。

## 2. shard 数据面

### 2.1 `shard pack`

```sh
packfs shard pack [--dataset-db=./dataset.db] --dataset-seq=N \
  [--output-dir=DIR] [--metadata-out=DIR] \
  [--io-mode=stream|legacy] [--io-chunk-size=8MiB]
```

- 读取 `t_shard`（planned/packed 均可重跑）和 `t_segment`；生成一个 DATA shard。
- 默认输出 `<dataset_dir>/shard/<shard_name>`；`--output-dir` 覆盖。
- bin 默认 `stream`：分块读写、buffer 复用、写时 checksum；`legacy` 复现整 segment 读入内存的旧路径。
- tar/iso 保持传统实现，`--io-mode` 不影响。
- 输出 `shards.tsv` + `replicas.tsv` 到 `--metadata-out`；不写 SQLite。
- 源文件缺失、segment 越界时直接报错。
- 可重复执行；已 packed 记录的 checksum 不一致时由 `dataset import-shard` 拒绝。

### 2.2 `shard preload`

```sh
packfs shard preload [--dataset-db=./dataset.db] --dataset-seq=N \
  [--source-path=FILE] [--metadata-out=DIR] [--io-chunk-size=8MiB]
```

- 只支持未压缩 bin shard；读取 dataset 计划，按 `--dataset-seq` 定位逻辑路径。
- 默认读取 `<shard_root>/<logical_path>`；`--source-path` 只能指向同一计划路径。
- 流式计算已有 shard 文件的 BLAKE3 checksum，输出 `shards.tsv` + `replicas.tsv`；不复制文件、不写 SQLite。
- 文件大小必须等于计划中的 segment 总大小。

### 2.3 `shard unpack`

```sh
packfs shard unpack [--dataset-db=./dataset.db] [--dataset-seq=N] --target-root=DIR \
  [--io-mode=stream|legacy] [--io-chunk-size=8MiB]
```

- 读取 dataset SQLite 与 shard 文件，按 segment 还原原始文件。
- 默认 `stream`：bin 按 segment 分块读写；segment 压缩流式解压；shard 压缩先解压到临时文件。
- `legacy` 保留整 shard `os.ReadFile` 的旧实现，仅用于基线对比。
- tar/iso 暂保持传统实现；不写数据库；shard 缺失时报数据不可用。
- 单 shard 与全量模式均按统一 dataset 解析规则定位：构建期 SQLite 副本 → 规范路径（全局文件优先、对象存储其次）→ arcset 布局/PG 临时副本回退。

### 2.4 `shard verify`

```sh
packfs shard verify (--dataset-db=./dataset.db | --arcset-id=ID) \
  [--dataset-seq=N] [--group=G] [--stripe-seq=S] [--pos=P] \
  [--checksum] [--json]
```

- dataset/arcset 作用域：检查逻辑 shard 是否有可用副本；`--checksum` 时重算 DATA/EC BLAKE3 checksum。
- arcset 作用域支持 `--group`、`--stripe-seq`、`--pos` 过滤；可据此校验单个 stripe 的 DATA/EC/PAD 副本。
- PAD 只检查 `size=0`；旧 `offline` 类型已移除并忽略，`node` 非本节点/`object` URI 返回 `NEED_STAGE`，`staging` 跳过；无可用副本记录时回退规范路径。
- 按 priority 尝试副本；只要一个副本通过，shard 有效；失败副本逐个报告。
- 只读；不更新 health/status。
- `stripe validate` 负责 stripe 级 DATA 校验；`shard verify` 是 shard 级原语。

### 2.5 `shard path`

```sh
packfs shard path (--dataset-db=./dataset.db | --arcset-id=ID) \
  [--dataset-seq=N] [--partition=P] [--group=G] [--stripe-seq=S] [--pos=P] \
  [--json|--tsv] [--require-available]
```

- 只读；返回逻辑 shard、大小、checksum、所有副本的 `kind`/`node_ip`/`root`/`rel_path`/绝对路径/`state`/`priority`/`available`。
- 没有数据文件也可以查询；无可用显式副本时输出合成的规范路径条目（`global`/`object`），仍不可用时 `available=false` 且带 `NEED_STAGE`。`--require-available` 时无可用副本直接失败。
- arcset 作用域通过 `t_stripe` join 过滤 group/stripe/pos。

### 2.6 `shard copy`

```sh
packfs shard copy (--dataset-db=./dataset.db | --arcset-id=ID) \
  (--dataset-seq=N | --partition=P --stripe-seq=S --pos=P) \
  --to-kind=global|node [--to-node=IP] --to-root=DIR \
  [--from-kind=...] [--from-node=...] [--from-root=...] \
  [--io-mode=stream|legacy] [--io-chunk-size=8MiB] [--metadata-out=DIR]
```

- 只支持当前进程可见的 POSIX 目录（本地盘或已挂载共享文件系统）。
- dataset 作用域按构建期 SQLite 副本优先，其次全局文件规范路径（dataset/arcset），再对象存储规范路径，必要时回退 PG 临时副本；目标仍是可访问的 POSIX 根。
- 默认 `stream`：8 MiB 分块拷贝，写时计算 checksum，`.tmp` 校验通过后 rename；`legacy` 保留旧的整体拷贝路径。
- 复制后校验 BLAKE3 checksum；不提供 `--move`。需要删除源文件时由外部 `rm` 完成，避免复制和删除耦合。
- 输出目标副本元数据；由 `dataset add-replica` 或 `arcset add-replica` 入库。
- 不做 SSH、对象存储、离线介质传输；这些由下游使用 `shard path` 的输出完成。

## 3. stripe 数据面

所有 `stripe` 命令：

- 使用 `--arcset-id`；除 `stripe list` 外，`--group` 缺省 0，`--stripe-seq` 必填；
- 除 `stripe list` 外，一次只处理一个 stripe；全量由外部按 stripe 循环；
- 只读 PG/SQLite 定位，不写元数据；
- `stripe pad/ec/recover` 输出 `shards.tsv` + `replicas.tsv`：EC/PAD 由 `arcset import-parity` 入库，恢复的 DATA 由 `arcset import-recovered` 入库；`stripe list` / `stripe show` / `stripe validate` 只输出报告。

### 3.1 `stripe list`

```sh
packfs stripe list --arcset-id=ID [--group=G] \
  [--state=open|full|ec_ready|stale] [--limit=N] [--offset=N] [--json]
```

- 只读；列出 arcset 内的 stripe，不读取 shard 文件。
- 输出 `group_no`、`stripe_seq`、`data_count`、`pad_count`、`ec_count`、`padded_size`、`ec_state` 和派生状态。
- 派生状态：`open`（data+pad<k）、`full`（data+pad=k）、`ec_ready`（full 且 EC 行齐全且 `ec_state=ready`）、`stale`（`ec_state=stale`）。`full` 与 `ec_ready` 可以同时成立；`--state` 按包含关系过滤。
- `--state` 可过滤 `open/full/ec_ready/stale`；`--limit` / `--offset` 用于分页。
- 供外部流水线领取待处理 stripe；不改变任何状态。

### 3.2 `stripe show`

```sh
packfs stripe show --arcset-id=ID [--group=0] --stripe-seq=N [--json]
```

- 只读；展示一个 stripe 的 `pos=0..k+m-1` 完整布局。
- 每个位置输出 `pos`、`type`（DATA/EC/PAD/缺失）、`logical_path`、`file_size`、`checksum`、副本数量及 `online/offline/staging` 分布。
- 输出 `padded_size`、`ec_state`、派生 `open/full/ec_ready/stale`，以及缺失/重复位置。
- 不读取 shard 内容；文件存在性和 checksum 由 `stripe validate` / `shard verify` 检查。

### 3.3 `stripe pad`

```sh
packfs stripe pad --arcset-id=ID [--group=0] --stripe-seq=N \
  [--output-dir=DIR] [--metadata-out=DIR]
```

- 只处理不满 k 个位置的 stripe；为缺失的 DATA 位置生成 0 字节 PAD 文件。
- `m=0` 时没有 PAD，命令 no-op。
- 不需要数据文件；不写 PG；输出 PAD 元数据，交 `arcset import-parity`。
- 已 full 的 stripe 为 no-op。
- `stripe pad` 是 PAD 文件的唯一创建者；`stripe ec` 不隐式创建 PAD。

### 3.4 `stripe ec`

```sh
packfs stripe ec --arcset-id=ID [--group=0] --stripe-seq=N \
  [--ec-chunk-size=8MiB] [--io-mode=stream|legacy] [--output-dir=DIR] [--metadata-out=DIR]
```

- `m=0` 时 no-op，没有 EC。
- `m>0` 时要求该 stripe 已 full（k 个位置为 DATA 或 PAD）；否则报错并提示先 `stripe pad`。
- 要求 full stripe 的 PAD 文件已存在；缺失时直接报错，不隐式创建。
- 一次读取 k 个 DATA，一次生成全部 m 个 EC；不允许按单个 EC 位置拆成 m 次调用。
- 从 PG 读取 placement 和副本；DATA 不可访问时返回 `NEED_STAGE`。
- 使用 [ec-streaming.md](ec-streaming.md) 的分块流式编码；`stream` 复用 buffer 并在写时计算每个 EC checksum，`legacy` 保留旧编码路径且 EC checksum 为空。
- 输出 EC 文件 + `shards.tsv`/`replicas.tsv`，交 `arcset import-parity` 入库。

### 3.5 `stripe validate`

```sh
packfs stripe validate --arcset-id=ID [--group=0] --stripe-seq=N
```

- 只校验一个 stripe 的 DATA/PAD 位置；`--group` 缺省 0，`--stripe-seq` 必填。
- DATA：存在、大小、BLAKE3 checksum；PAD：存在、大小=0；不读 EC，不做 RS。
- 没有 `--stage`，没有 `--ec-chunk-size`，没有整个 arcset 模式；全量由外部按 stripe 循环。
- 失败返回失败 shard 数量和位置；成功 `failed=0`。
- 不更新全局 `status`/`health`；`completed` 由 `arcset complete` 显式设置。
- EC 校验属于恢复流水线：按需取回 EC，用 `shard verify --checksum --group/--stripe-seq` 校验，集齐 k 个 survivor 后恢复。
- 语义见 [validate.md](validate.md)。

### 3.6 `stripe recover`

```sh
packfs stripe recover --arcset-id=ID [--group=0] --stripe-seq=N \
  [--ec-chunk-size=8MiB] [--output-dir=DIR] [--metadata-out=DIR]
```

- 以单个 stripe 的 k+m 位置为基本单元，参数与 `stripe validate` 对齐。
- 先对 k+m 位置做 DATA/EC checksum 和 PAD 大小校验，选出 k 个有效 survivor；无效 DATA 不作为 survivor。
- 一次读取 k 个 survivor，重建该 stripe 所有坏 DATA；输出 checksum 与元数据不一致时不发布。
- 只重建 DATA；EC 修复走 `stripe ec` + `arcset import-parity`。
- 不写 PG；输出 `shards.tsv` + `replicas.tsv`，由 `arcset import-recovered --metadata-dir` 导入。
- 不更新全局 `status`/`health`。

## 4. dataset 控制面

### 4.1 `dataset create`

```sh
packfs dataset create --root-dir=DIR [--dataset-db=./dataset.db] \
  [--store-root=DIR] [--name=NAME] [--shard-root=DIR] \
  [--format=bin] [--compress=...] --shard-max-bytes=N \
  [--group-regex=...] [--group-index=N] [--group-size=N] \
  [--plan-file=FILE] [--io-mode=stream|legacy]
```

- 未指定 `--dataset-db` 且未设置 store root 时，在当前目录创建 `dataset.db`；`--dataset-db` 覆盖。
- 未指定 `--dataset-db` 且设置 `PACKFS_STORE_ROOT` 或 `--store-root` 时，创建 `$STORE_ROOT/datasets/<dataset_key>/dataset.db`，并写入 `dataset_key` / `default_root`。
- 扫描 `--root-dir`，写 `t_file`、`t_shard(state=planned)`、`t_segment`；`status=building`；metadata 写入 `create_time`。
- 默认 `stream` 不计算源文件 checksum；`legacy` 保留旧的逐文件 checksum。
- 不生成 shard 文件；配置 `PACKFS_PG_URL` 时登记 `t_dataset_ref` 与 `t_dataset_shard_summary`，登记失败返回错误；未配置 PG 时只写本地 SQLite。
- 默认 shard 输出目录为 `<dataset_dir>/shard/`；`--shard-root` 覆盖。
- `--shard-max-bytes` 必填且 > 0；加入 arcset 时还必须与 arcset 一致。
- `--group-regex` / `--group-index` / `--group-size` 按文件名分组。
- dataset 内顺序由 `t_shard.seq` 决定：默认按扫描/分组顺序；传 `--plan-file` 时按 plan.tsv 行顺序分配。平台不再提供运行时排序参数。
- `--plan-file` 应用应用侧生成的 plan.tsv，决定 shard 名称和 segment 组成；平台不解析时间/channel/扩展名。plan 必须完整覆盖全部扫描文件，失败时不会创建 dataset。
- 不传 `--plan-file` 时按 `<seq>.<format>` 生成默认计划。
- 输出 `dataset_uid`、`sqlite_path`、`shard_count`。

### 4.2 `dataset import-shard`

```sh
packfs dataset import-shard [--dataset-db=./dataset.db] --metadata-dir=DIR
```

- 读取 `shard pack` / `shard preload` 的 `shards.tsv` + `replicas.tsv`。
- 更新 `t_shard.state=packed`、`file_size`、`checksum`；插入构建期 `t_shard_replica`（仅 `building`）。
- 按 `(dataset, seq)` 幂等 upsert；已有 packed 记录与 TSV checksum 不一致时拒绝。
- 配置 PG 时增量更新对应 `t_dataset_shard_summary` 行及 dataset 聚合字段（`shard_bytes` 等）；未配置 PG 时只写 dataset SQLite。

### 4.3 `dataset add-replica` / `remove-replica`

```sh
packfs dataset add-replica [--dataset-db=./dataset.db] --metadata-dir=DIR
packfs dataset remove-replica [--dataset-db=./dataset.db] --dataset-seq=N --kind=... [--node=...] [--root=...]
```

- 构建期副本登记/删除；只写 dataset SQLite；`built` 后拒绝修改。
- 交接后改用 `arcset add-replica` / `remove-replica`。

### 4.4 `dataset mark-built`

```sh
packfs dataset mark-built [--dataset-db=./dataset.db] [--io-mode=stream|legacy]
```

- 检查所有 shard 已 packed、文件存在、大小与记录一致。
- 默认 `stream` 不重读 shard 算 checksum；`legacy` 保留全量 checksum 校验。
- 写 `metadata.shard_count`、`metadata.build_completed_at`；置 `status=built`；冻结 SQLite（只读）。
- 配置 PG 时同步 `t_dataset_ref`（`status`、`build_completed_at` 等）、shard 摘要及 metadata 扩展摘要；未配置 PG 时只写 dataset SQLite。
- 已 built 幂等；配置 PG 时会刷新摘要。
- dataset SQLite 中应用自定义表不会被删除或修改；其可检索摘要随 metadata 同步，明细不进入 PG。

### 4.5 `dataset list-shards` / `list`

```sh
packfs dataset list-shards [--dataset-db=./dataset.db] [--state=planned|packed]
packfs dataset read-file [--dataset-db=./dataset.db] --file-path=REL [--output=FILE]
packfs dataset list [--dataset-dir=DIR] [--name=...] [--status=building|built]
```

- 只读；`list-shards` 供调度器领取任务。
- `list` 默认扫描当前目录，并识别扁平 `<uid>.db` 和固定目录 `<dataset_key>/dataset.db`；输出 UID/名称/状态/文件数/shard 数。

### 4.6 `dataset register` / `sync` / `touch-access`

```sh
packfs dataset register [--dataset-db=./dataset.db]
packfs dataset sync [--dataset-dir=.]
packfs dataset touch-access [--dataset-db=./dataset.db | --dataset-uid=UID]
```

- `register` / `sync` 用于历史 dataset 或未配置 PG 时创建的 dataset 补登记：从 SQLite 读取 dataset 与 shard，写入 `t_dataset_ref` 和 `t_dataset_shard_summary`；要求配置 PG。
- `touch-access` 单调更新 dataset 级 `t_dataset_ref.last_access_at`；`--dataset-db` 模式在未登记时先补登记；`--dataset-uid` 模式要求已登记。`shard unpack`、`shard copy`、`dataset read-file` 和 FUSE 实际读取会调用同一更新入口；`shard path` / `verify` / `fsck` / 列表检索不更新。
- `read-file` 基于 `fsops.OpenDataset` 构建索引，按 `file-path` 顺序输出文件内容到 stdout（或 `--output` 指定的文件）；要求 dataset 已 built 且磁盘副本可用。

## 5. arcset 控制面

### 5.1 `arcset create`

```sh
packfs arcset create --name=NAME [--target-root=DIR] [--store-root=DIR] \
  --ec=K[+M] [--groups=N] [--layout=raid3|raid5] \
  [--partition-width=2] [--seq-width=3] \
  --partition-capacity=BYTES --shard-max-bytes=N
```

- 参数与容量模型见 [arcset-lifecycle.md](arcset-lifecycle.md) §1。
- `--shard-max-bytes` 必填且 > 0；`stripes_per_group = floor(partition_capacity / shard_max_bytes)` 自动推导并写入 `t_arcset.metadata`，结果必须 ≥ 1。
- `partition_count = group_count × (k+m)`，必须 ≤ `10^partition_width - 1`。
- 写 PG `t_arcset`，`status=building`；不再有 `defined`。
- `--target-root` 写入 `current_path`；未指定且设置 `PACKFS_STORE_ROOT`/`--store-root` 时，使用 `$STORE_ROOT/arcsets/arcset_<id>/` 并写入 `arcset_key` / `default_root`。

### 5.2 `arcset append`

```sh
packfs arcset append --id=ID [--dataset-db=./dataset.db] [--dataset-key=KEY]
```

- 读取 dataset SQLite 的计划；不要求 `status=built`，`building` 也可以 append。
- 校验 `format` / `compress` 与 arcset 一致；dataset 的 `shard_max_bytes` 必须 > 0 且等于 arcset。
- 写 PG `t_dataset_ref` / `r_arcset_dataset_ref`，分配 `dataset_key` / `append_order`；复用已有 `t_dataset_ref` 并补全/更新 dataset 与 shard 摘要，metadata 合并不覆盖其他扩展键。
- **不构建 shard、不冻结 SQLite**；冻结由 `dataset mark-built` 完成。
- `completed` 且追加新 dataset 时回到 `building`；已有 relation 幂等返回。
- 不因其他 stripe 正在 EC 而阻塞；受影响 stripe 由 `import-data-shard` 置 `stale`。

### 5.3 `arcset import-data-shard`

```sh
packfs arcset import-data-shard --id=ID --dataset-uid=UID --dataset-seq=N
```

- 只登记一个 packed DATA shard；`--dataset-uid` 和 `--dataset-seq` 都必填。
- 支持乱序导入（如 0、1、3、2）；`global_order = 前面 dataset 的 shard_count 之和 + dataset_seq`，与导入顺序无关。
- 按 `global_order` 计算 `group_no` / `stripe_seq` / `pos` / `partition`；`t_stripe` 不存在时创建。
- 允许逻辑槽位暂时空洞；目标槽位已有 PAD 时替换该 PAD 行；若该 stripe 已有 EC 行或 `ec_state=ready/stale`，删除旧 EC 行并置 `stale`；若从未有 EC，保持 `pending`。
- 拒绝 `file_size > shard_max_bytes` 的 shard；容量由逻辑槽位和该上界保证，不再逐 shard 汇总 partition 用量。
- 创建/复用 stripe；m>0 首次写入 `ec_state=pending`，m=0 为 `none`。
- 写 PG `t_shard(DATA)` placement；不自动写默认副本记录；幂等。历史 dataset 若 `t_dataset_shard_summary` 缺失或 metadata 无 `shard_count`，按 `t_dataset_ref.sqlite_path` 自动补登记。
- 不移动文件；不生成 EC；要求 arcset 为 `building`。恢复已有 DATA 用 `import-recovered`。
- 所有 shard 是否齐由 `arcset complete` 检查；外部调度器可任意顺序循环调用本命令补漏。

### 5.4 `arcset import-recovered`

```sh
packfs arcset import-recovered --id=ID --metadata-dir=DIR
```

- 消费 `stripe recover` 输出的 `shards.tsv` + `replicas.tsv`，只接受 DATA 行。
- 要求目标 DATA 行已存在；更新大小、checksum 和非规范临时副本，不创建新 placement。
- 改写已有 DATA 时，m>0 且该 stripe 已有 EC 行或 `ec_state=ready/stale` 则删除 EC 行并置 `stale`；从未有 EC 保持 `pending`；m=0 保持 `none`。`import-recovered` 不替换 PAD。
- 只写 PG；不移动文件；幂等。
- `building` / `completed` 下都允许，用于修复已有 DATA；新增 placement 必须先 `arcset append` 回到 `building` 并使用 `import-data-shard`。

### 5.5 `arcset import-parity`

```sh
packfs arcset import-parity --id=ID --metadata-dir=DIR
```

- 消费 `stripe ec` / `stripe pad` 的 `shards.tsv` + `replicas.tsv`。
- 要求目标 stripe 已存在；注册大小、checksum，按 stripe 替换旧 EC/PAD 行，仅非规范/额外副本写入 `t_shard_replica`，并用 TSV 的 `padded_size` 更新 `t_stripe.padded_size`。
- 成功后若该 stripe EC 行齐全（`ec_count=m`）置 `ec_state=ready`；只导入 PAD 时保持 `pending`。
- 不生成 shard 文件；不改变 `status`；`building` / `completed` 下都允许修复 EC/PAD。
- 完成由 `arcset complete` 显式设置。

### 5.6 `arcset add-replica` / `remove-replica`

```sh
packfs arcset add-replica --id=ID --metadata-dir=DIR
packfs arcset remove-replica --id=ID --partition=P --stripe-seq=S --pos=P --kind=... [--node=...] [--root=...]
```

- 临时/额外副本登记/删除；只写 PG，规范默认路径不写入。

### 5.7 `arcset complete`

```sh
packfs arcset complete --id=ID
```

- 只读 PG 元数据，不读 shard 文件，不计算 checksum。
- 检查布局完整性，随后清空该 arcset 的 `t_shard_replica`：
  - 至少一个 stripe；每个 dataset 的 DATA 行数与 relation 的 `shard_count` 一致；
  - DATA 行有 `checksum`、`pos` 和所属 stripe；
  - `m>0` 时每个 stripe full，EC/PAD 行齐全，DATA/EC 的 `checksum` 非空，PAD 的 `file_size=0`；
  - `m>0` 时每个 stripe `ec_state=ready`，且每个 stripe full；
  - `m=0` 时只要求 DATA 行完整，最后一个 stripe 可以不满 k。
- 成功后置 `status=completed`；不修改 `health`；`parity_degraded` 是查询时由 stripe 派生的展示字段。
- 已 `completed` 时幂等返回。
- `completed` 表示“布局完整、可导出”，不表示全量 checksum/EC 校验通过。

### 5.8 `arcset expand`

```sh
packfs arcset expand --id=ID --add-groups=N
```

- 增加 `group_count` 和 partition；不改变已有 stripe/shard、layout。
- 新 `partition_count` 不得超过 `partition_width` 上限。

### 5.8.1 `arcset release-disk`

```sh
packfs arcset release-disk --id=ID [--partition=P] [--kind=global|node] [--dry-run]
```

- 解析 arcset shard 的可用磁盘副本（`global` / `node`），在 `--partition` 过滤范围内删除物理文件及对应 `t_shard_replica` 记录；`--dry-run` 仅统计不删除。
- 不触碰 `object` 副本；路径必须位于副本 root 之下。用于 D2T 写带并校验成功后的磁盘副本释放。

### 5.9 `arcset export`

```sh
packfs arcset export --id=ID [--target-root=DIR]
```

- 从 PG 生成 `arcset.json`；要求 `status=completed`。
- 不复制 dataset SQLite；不改变状态；可重复执行。
- export 是快照，不是验收：manifest 原样带出 `health` / `parity_degraded`（派生值）。
- 不对 shard 文件做存在性、checksum 或 EC 校验。

### 5.10 `arcset list` / `show`

- `arcset list`：查询 PG，列出 arcset；输出 ID、name、status、health、path，可选显示派生的 `build_phase` / `parity_degraded`；不再提供 `--id` 模式。
- `arcset show --id=ID`：查看单个 arcset，输出 status/health、容量、dataset relation、stripe 数量与完成度。
- `build_phase` / `parity_degraded` 由 stripe 查询时派生，不存 `t_arcset`。
- stripe 明细用 `stripe list` / `stripe show`；arcset show 只给汇总。

## 6. DB 字段

### 6.1 dataset SQLite

完整 DDL 见 [`build/sqlite/dataset_schema.sql`](../../build/sqlite/dataset_schema.sql)。

| 表 | 关键字段 |
|----|----------|
| `t_dataset` | `id`、`uid`、`name`、`status`、`metadata`、`current_path` |
| `t_file` | `id`、`file_path`、`file_size`、`metadata`、`checksum`、`dataset` |
| `t_shard` | `id`、`dataset`、`seq`、`type=DATA`、`logical_path`、`state`、`file_size`、`checksum`、`metadata`、`last_check` |
| `t_shard_replica` | `shard`、`kind`、`node_ip`、`root`、`rel_path`、`state`、`priority`、`metadata`、`last_check` |
| `t_segment` | `offset`、`size`、`csize`、`shard`、`file`、`file_offset`、`file_size` |

- `t_shard.state`：`planned` / `packed`；`packing` / `failed` 不作为持久状态。
- `t_shard.logical_path` 为 dataset 规范相对路径（通常 `<shard_name>`）。
- 冻结在 `dataset mark-built` 完成；之后只读。

### 6.2 PostgreSQL

完整 DDL 见 [`build/postgres/arcset_schema.sql`](../../build/postgres/arcset_schema.sql)（v1 baseline）和 `internal/db/postgres_migrations/`；目标表结构见 [objects.md](objects.md) §7。

| 表 | 关键字段 |
|----|----------|
| `t_dataset_ref` | `uid`、`name`、`sqlite_path`、`status`、`format`、`compress`、`shard_max_bytes`、`num_files`、`total_bytes`、`shard_count`、`shard_bytes`、`metadata`、`create_time`、`build_completed_at`、`last_access_at` |
| `t_dataset_shard_summary` | `dataset_ref`、`seq`、`logical_path`、`file_size`、`checksum`、`state` |
| `t_arcset` | `name`、`metadata`、`status`、`health`、`last_check`；`status` 只有 `building` / `completed`；`build_phase` / `parity_degraded` 为查询时派生，不落库 |
| `r_arcset_dataset_ref` | `arcset`、`dataset_ref`、`dataset_key`、`append_order` |
| `t_stripe` | `id`、`arcset`、`group_no`、`stripe_seq`、`padded_size`、`ec_state`、`metadata` |
| `t_shard` | `stripe`、`dataset_ref`、`dataset_key`、`seq`、`type`、`logical_path`、`partition`、`pos`、`file_size`、`checksum`、`metadata` |
| `t_shard_replica` | `shard`、`kind`、`node_ip`、`root`、`rel_path`、`state`、`priority`、`metadata` |

- PG 的 `t_shard` 只保存 arcset 层；EC/PAD 的 `dataset_ref` 为空。
- `t_dataset_shard_summary` 保存 dataset 级 shard 摘要（`planned/packed`），供不打开 dataset.db 的检索使用；DATA 加入 arcset 后通过 `(dataset_ref, seq)` 与 `t_shard` 逻辑关联。PG 不复制应用自定义索引明细。
- `t_shard` 不直接引用 `arcset`，归属由 `stripe -> arcset` 表达；不再有 `group_no` / `stripe_seq` 列。
- `logical_path` 为 arcset 规范相对路径（`<partition>/<logical_name>`）。
- DATA 的 `file_size` / `checksum` 是 dataset 快照。
- `ec_state`：`none` / `pending` / `ready` / `stale`。
- `arcset complete` / `export` / `show` 的 `build_phase`、`parity_degraded` 从 `v_stripe` 派生。

arcset metadata：

| key | 说明 |
|-----|------|
| `ec` | `"8+4"`；无 EC 为 `"8+0"` |
| `group_count` | 分区组数 |
| `layout` | `raid3` / `raid5` |
| `partition_width` | 默认 2，最大 3 |
| `seq_width` | 默认 3，最大 5 |
| `partition_capacity` | 单分区容量 |
| `shard_max_bytes` | 创建时必填；所有关联 dataset 必须一致 |
| `stripes_per_group` | `floor(partition_capacity / shard_max_bytes)`，创建时写入，placement 只读该值 |
| `data_capacity` / `raw_capacity` | `data_capacity = k × group_count × stripes_per_group × shard_max_bytes`（逻辑容量）；`raw_capacity = (k+m) × group_count × partition_capacity`（物理规划） |
| `format` / `compress` | 首次 append 继承 |
| `shard_count` / `total_bytes` | 统计 |

## 7. 状态矩阵

### dataset

```text
create(plan) ──> building ──mark-built──> built + frozen
```

- `shard pack` / `dataset import-shard` 在 `building` 执行。
- `dataset mark-built` 要求全部 shard packed；置 `built` 并冻结。

### stripe

| 操作 | open | full | ec_ready | stale |
|------|:--:|:--:|:--:|:--:|
| `stripe pad` | ✅ | no-op | no-op | no-op |
| `stripe ec` | ❌（先 pad） | ✅ | ✅（重算） | ✅（重算） |
| `stripe validate` | ✅ | ✅ | ✅ | ✅ |
| `stripe recover` | ❌（先 pad） | ✅ | ✅ | ✅ |
| `arcset import-parity` | ✅（PAD） | ✅ | ✅ | ✅ |
| `arcset complete` | ❌ | ❌ | ✅ | ❌ |

> `m=0` 时没有 EC，最后 stripe 可以不满；`complete` 只检查 DATA 行完整。上表的 open/full 限制适用于 `m>0`。`stripe list` / `stripe show` 只读，不改变状态。

### arcset

| 命令 | building | completed |
|------|:--:|:--:|
| append | ✅ | ✅（回 building） |
| import-data-shard | ✅ | —（先 append 回 building） |
| import-recovered | ✅ | ✅（修复已有 DATA） |
| import-parity | ✅ | ✅（修复 EC/PAD） |
| complete | ✅（m=0 DATA 完整；m>0 全部 ec_ready） | ✅（幂等） |
| expand | ✅ | ✅ |
| export | — | ✅ |

- `stripe pad/ec/validate/recover` 是数据命令，不改变状态；`import-data-shard` / `import-recovered` / `import-parity` 写 stripe/shard 元数据。
- `complete` 只做元数据完整性检查并置 `status=completed`；不读文件、不更新 `health`。
- 同一 stripe 的控制面写操作串行；不同 stripe 可以并行。
- `stripe list` / `stripe show` 是只读查询；不参与状态矩阵。

## 8. 实现状态

1. PG schema：已新增 `t_stripe` 和 `v_stripe`；`t_shard` 只引用 `stripe`；`t_arcset` 已删除 `build_phase` / `parity_degraded`。
2. 控制面：`arcset import-data-shard` / `import-recovered` / `import-parity` 维护 `t_stripe.ec_state`；`complete` 按 stripe 检查。
3. 数据面：`stripe list/show/pad/ec/validate/recover` 已实现；旧 `shard ec/pad/recover`、`arcset validate/recover`、`arcset import-shard` 已删除。
4. 控制面：`arcset list --id` 已删除；`arcset show/export` 使用派生字段。
5. WebUI pipeline、示例脚本和 CLI 文档已同步。
6. 旧命令与旧字段已清理。
7. `dataset create` / `arcset create` 已支持 `PACKFS_STORE_ROOT`/`--store-root` 固定目录默认路径；`dataset list` / WebUI / `fs mount --source-root` 已支持固定目录发现；`node_root` 待补。

## 9. 待定

1. `t_shard` 是否保留不可变 `arcset` 冗余列，用于 `(arcset, logical_path)` 唯一索引。
2. `t_shard.partition` 保留为列还是完全派生。
3. `t_arcset` 是否增加 `ec_k` / `ec_m` 列，便于视图和约束。
4. 孤儿 shard 扫描是否由 `fsck` 的 arcset 级扩展实现，而不是 `stripe` 命令。
5. `health` 是否下移到 stripe 级。
6. `completed` 下 `import-recovered` / `import-parity` 仅用于修复已有行；是否需要更严格的修复校验待定。
7. 删除全部 shard 后，空 `t_stripe` 行是否级联清理。
