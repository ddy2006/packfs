# 命令与 DB 字段

> 2026-12 新设计：数据面与元数据面分离。核心命令已切换，当前状态见 [README.md](README.md)。
> 目录、规范路径、副本与定位见 [shard-location.md](shard-location.md)；arcset 生命周期、容量与 EC 状态机见 [arcset-lifecycle.md](arcset-lifecycle.md)；DDL 最终以 `build/sqlite/dataset_schema.sql`、`build/postgres/arcset_schema.sql` 为准。
> 旧命令不保留，不考虑兼容性。

## 0. 通用规则

- **数据面命令**：只读写 shard 文件，不写 SQLite/PG；输出 shard 文件和 `--metadata-out` 元数据片段。
- **元数据面命令**：只写 SQLite/PG，不在命令内部做大文件拷贝；消费数据面的元数据片段，幂等入库。
- **`--dataset-db` 缺省**：未指定时使用当前目录的 `./dataset.db`。适用于所有 dataset 作用域命令。
- **双作用域命令**：`shard verify` / `shard path` / `shard copy` 指定 `--arcset-id` 时走 PG；否则按 dataset 作用域使用 `--dataset-db`（缺省 `./dataset.db`）。
- **数据面必须有元数据源**：`--dataset-db` 或 `--arcset-id`；没有元数据无法解析逻辑 shard，直接报错。
- **元数据在、数据文件不在**：`shard path` / `dataset list-shards` 可以返回记录并标记 `available=false`；`shard pack/ec/copy` 在真正读数据时报 `NEED_STAGE` 或数据不可用。
- **控制面串行**：同一 arcset 的元数据写操作由 router 串行调用；dataset SQLite 单写者。
- **无跨库事务**：dataset SQLite 与 PG 分层写入，操作必须幂等，失败可重试。

## 1. 命令总览

### 数据面：`packfs shard`

| 命令 | 作用域 | 必须的元数据 | 作用 |
|------|--------|--------------|------|
| `shard pack` | dataset DATA | `--dataset-db` | 打包一个 DATA shard，输出 shard 文件和元数据 |
| `shard preload` | dataset DATA | `--dataset-db` | 对已有 shard 文件流式 SHA，输出元数据 |
| `shard unpack` | dataset DATA | `--dataset-db` | 解包 DATA shard 为原始文件 |
| `shard ec` | arcset | `--arcset-id` | 按 stripe 生成 EC |
| `shard pad` | arcset | `--arcset-id` | 为最后的不满 stripe 生成 0 字节 PAD |
| `shard recover` | arcset | `--arcset-id` | 按 stripe 重建缺失 DATA/EC shard |
| `shard verify` | 两者 | `--dataset-db` 或 `--arcset-id` 二选一 | 检查副本可用性，可选 SHA-256 校验 |
| `shard path` | 两者 | `--dataset-db` 或 `--arcset-id` 二选一 | 查询副本绝对路径、大小、checksum、可用性；URI 未实现 |
| `shard copy` | 两者 | `--dataset-db` 或 `--arcset-id` 二选一 | 在 POSIX 可见目录间复制/迁移 shard |

### dataset 元数据面：`packfs dataset`

| 命令 | 作用 |
|------|------|
| `dataset create` | 创建 SQLite，扫描文件，写 `t_file` + `t_shard(planned)` + `t_segment`；不打包 |
| `dataset import-shard` | 消费 `shard pack` 结果，更新 packed 状态和 dataset 副本 |
| `dataset add-replica` / `remove-replica` | 构建期副本登记/删除 |
| `dataset mark-built` | 检查全部 packed、存在性和大小，置 `built`，冻结 SQLite |
| `dataset list-shards` | 只读查询计划/packed 状态 |
| `dataset list` | 扫描 dataset 目录，列出现有 dataset |

### arcset 元数据面：`packfs arcset`

| 命令 | 作用 |
|------|------|
| `arcset create` | 定义 arcset |
| `arcset append` | 注册 dataset 计划；不构建、不冻结 |
| `arcset import-shard` | 逐 shard 登记 DATA placement + replica |
| `arcset import-data` | 批量对账/补漏 DATA placement |
| `arcset import-ec` | 消费 `shard ec`/`shard pad` 结果，登记 EC/PAD 行和副本 |
| `arcset add-replica` / `remove-replica` | 交接后副本登记/删除 |
| `arcset validate` | stripe 级 DATA 校验，返回失败 shard 数量；不更新全局 health/status |
| `arcset recover` | stripe 级 DATA 恢复；校验 k+m 位置，选出 k 个有效 survivor，一次重建全部坏 DATA |
| `arcset complete` | 元数据完整性检查后置 `completed`；不读 shard、不改 health |
| `arcset expand` | 显式增加分区组 |
| `arcset export` / `list` / `show` | 只读查询与导出 |

### 已移除命令

`shard make`、`shard validate`、`dataset unpack`、`dataset create --gen-only`、`arcset build-data`、`arcset make-ec` 全部移除，由上面的数据面/元数据面命令替代。旧的整体 `arcset recover` 已删除；条带级 `arcset recover` 见 4.8。

## 2. 数据面命令

### 2.1 `shard pack`

```sh
packfs shard pack [--dataset-db=./dataset.db] --dataset-seq=N \
  [--output-dir=DIR] [--metadata-out=DIR] \
  [--io-mode=stream|legacy] [--io-chunk-size=8MiB]
```

- 读取 `t_shard`（planned/packed/failed 均可重跑）和 `t_segment`；生成一个 DATA shard。
- 默认输出 `<dataset_dir>/shard/<shard_name>`；`--output-dir` 覆盖。
- bin 默认 `stream`：分块读写、buffer 复用、写时 SHA；`legacy` 复现整 segment 读入内存的旧路径。
- tar/iso 保持传统实现，`--io-mode` 不影响。
- 输出 `shards.tsv` + `replicas.tsv` 到 `--metadata-out`；不写 SQLite。
- 源文件缺失、segment 越界时直接报错。
- 可重复执行；当前每次都重新生成并覆盖输出。已 packed 记录的 checksum 不一致时由 `dataset import-shard` 拒绝。

### 2.1.1 `shard preload`

```sh
packfs shard preload [--dataset-db=./dataset.db] --dataset-seq=N \
  [--source-path=FILE] [--metadata-out=DIR] [--io-chunk-size=8MiB]
```

- 只支持未压缩 bin shard；读取 dataset 计划，按 `--dataset-seq` 定位逻辑路径。
- 默认读取 `<shard_root>/<logical_path>`；`--source-path` 只能指向同一计划路径，不能指向其他目录。
- 流式计算已有 shard 文件的 SHA-256，输出 `shards.tsv` + `replicas.tsv`；不复制文件、不写 SQLite。
- 文件大小必须等于计划中的 segment 总大小；预置路径必须在 shard root 下，后续 `arcset import-data` 才能按 dataset 逻辑路径定位。

### 2.2 `shard unpack`

```sh
packfs shard unpack [--dataset-db=./dataset.db] [--dataset-seq=N] --target-root=DIR \
  [--io-mode=stream|legacy] [--io-chunk-size=8MiB]
```

- 读取 dataset SQLite 与 shard 文件，按 segment 还原原始文件。
- 默认 `stream`：bin 按 segment 分块读写，不把整个 shard 读入内存；segment 压缩流式解压；shard 压缩先解压到临时文件。
- `legacy` 保留整 shard `os.ReadFile` 的旧实现，仅用于基线对比。
- tar/iso 暂保持传统实现；不写数据库；shard 缺失时报数据不可用。

### 2.3 `shard ec`

```sh
packfs shard ec --arcset-id=ID [--group=G] [--stripe-seq=S] \
  [--ec-chunk-size=8MiB] [--io-mode=stream|legacy] [--metadata-out=DIR]
```

- 从 PG 读取 placement 和副本，按 stripe 生成 EC 文件。
- 只处理已满 k 个 DATA 的 stripe；最后不满 stripe 先用 `shard pad` 补齐。
- DATA 不在本节点且没有可访问副本时返回 `NEED_STAGE`；需要先 `shard copy` 或由下游取回。
- 使用 [ec-streaming.md](ec-streaming.md) 的分块流式编码；`stream` 复用 buffer 并在写时计算每个 EC SHA，`legacy` 保留旧编码路径且 EC SHA 为空；不写 PG。
- 输出 EC 文件 + `shards.tsv`/`replicas.tsv`，交 `arcset import-ec` 入库。

### 2.4 `shard pad`

```sh
packfs shard pad --arcset-id=ID [--group=G] [--stripe-seq=S] [--metadata-out=DIR]
```

- 为最后一个不满 stripe 的缺失 DATA 位置生成 0 字节 PAD 文件。
- 不需要数据文件；不写 PG；输出 PAD 元数据，交 `arcset import-ec`。

### 2.5 `shard recover`

```sh
packfs shard recover --arcset-id=ID [--group=G] [--stripe-seq=S] \
  [--target=data|ec|all] [--ec-chunk-size=8MiB] \
  [--io-mode=stream|legacy] [--metadata-out=DIR]
```

- 从条带中至少 k 个可用 shard 重建缺失 DATA/EC。
- `stream` 在写时计算 SHA，DATA 与期望值一致后才 rename；`legacy` 写完后重读计算 SHA。
- 不写 PG；输出重建文件和元数据，DATA 用 `arcset import-shard` 入库，EC/PAD 用 `arcset import-ec`。

### 2.6 `shard verify`

```sh
packfs shard verify (--dataset-db=./dataset.db | --arcset-id=ID) \
  [--dataset-seq=N] [--checksum] [--json]
```

- dataset/arcset 作用域：检查逻辑 shard 是否有可用副本；`--checksum` 时重算 DATA shard SHA-256。
- 目标：`shard verify` 是 DATA/EC/PAD 的 shard 级校验原语；EC 校验在恢复流水线中使用。`arcset validate` 只做 stripe 级 DATA 校验。
- 只读；不更新 health。

### 2.7 `shard path`

```sh
packfs shard path (--dataset-db=./dataset.db | --arcset-id=ID) \
  [--dataset-seq=N] [--partition=P] [--stripe-seq=S] [--pos=P] \
  [--json|--tsv] [--require-available]
```

- 只读；返回逻辑 shard、大小、sha256、所有副本的 `kind`/`node_ip`/`root`/`rel_path`/绝对路径（URI 未实现）/`state`/`priority`/`available`。
- 没有数据文件也可以查询；默认仍返回记录，`available=false`。`--require-available` 时无可用副本直接失败。
- 供外部程序做 copy、取回、介质写入；外部复制后由 `add-replica` 登记。

### 2.8 `shard copy`

```sh
packfs shard copy (--dataset-db=./dataset.db | --arcset-id=ID) \
  (--dataset-seq=N | --partition=P --stripe-seq=S --pos=P) \
  --to-kind=global|node [--to-node=IP] --to-root=DIR \
  [--from-kind=...] [--from-node=...] [--from-root=...] [--move] \
  [--io-mode=stream|legacy] [--io-chunk-size=8MiB] [--metadata-out=DIR]
```

- 只支持当前进程可见的 POSIX 目录（本地盘或已挂载共享文件系统）。
- 默认 `stream`：8 MiB 分块拷贝，写时计算 SHA，`.tmp` 校验通过后 rename；`legacy` 保留 `io.Copy` 旧路径。
- 复制后校验 SHA-256；`--move` 在目标校验通过后删除源文件。
- 输出目标副本元数据；由 `dataset add-replica` 或 `arcset add-replica` 入库。
- 不做 SSH、对象存储、离线介质传输；这些由下游使用 `shard path` 的输出完成。

## 3. dataset 元数据面

### 3.1 `dataset create`

```sh
packfs dataset create --root-dir=DIR [--dataset-db=./dataset.db] \
  [--name=NAME] [--shard-root=DIR] \
  [--format=bin] [--compress=...] [--shard-max-bytes=N] \
  [--group-regex=...] [--group-index=N] [--group-size=N] \
  [--shard-sort-regex=...] [--shard-sort-index=...] [--io-mode=stream|legacy]
```

- 默认在当前目录创建 `dataset.db`；`--dataset-db` 覆盖。
- “空 dataset”指已有计划（`t_file` + `t_shard(planned)` + `t_segment`）、尚无 packed shard；不提供没有文件清单的空 dataset。
- 扫描 `--root-dir`，写 `t_file`、`t_shard(state=planned)`、`t_segment`；`status=building`。
- 默认 `stream` 不计算源文件 SHA；`legacy` 保留旧的逐文件 SHA，用于基线复现。
- 不生成 shard 文件；不访问 PG。
- 默认 shard 输出目录为 `<dataset_dir>/shard/`；`--shard-root` 覆盖。
- `--group-regex` / `--group-index` / `--group-size` 按文件名分组；`shard_sort_regex` / `shard_sort_index` 写入 dataset metadata，用于 arcset 导入排序。
- 输出 `dataset_uid`、`sqlite_path`、`shard_count`。

### 3.2 `dataset import-shard`

```sh
packfs dataset import-shard [--dataset-db=./dataset.db] --metadata-dir=DIR
```

- 读取 `shard pack` 的 `shards.tsv` + `replicas.tsv`。
- 更新 `t_shard.state=packed`、`file_size`、`sha256`；插入 `t_shard_replica`。
- 按 `(dataset, seq)` 幂等 upsert；已有 packed 记录与 TSV checksum 不一致时拒绝，首次入库的 checksum 由 `dataset mark-built` 最终校验。
- 只写 dataset SQLite，不写 PG。

### 3.3 `dataset add-replica` / `remove-replica`

```sh
packfs dataset add-replica [--dataset-db=./dataset.db] --metadata-dir=DIR
packfs dataset remove-replica [--dataset-db=./dataset.db] --dataset-seq=N --kind=... [--node=...] [--root=...]
```

- 构建期副本登记/删除；只写 dataset SQLite。
- 交接后改用 `arcset add-replica` / `remove-replica`。

### 3.4 `dataset mark-built`

```sh
packfs dataset mark-built [--dataset-db=./dataset.db] [--io-mode=stream|legacy]
```

- 检查所有 shard 已 packed、文件存在、大小与记录一致。
- 默认 `stream` 不重读 shard 算 SHA；`legacy` 保留全量 checksum 校验。
- 写 `metadata.shard_count`；置 `status=built`；冻结 SQLite（只读）。
- 已 built 幂等；不访问 PG。

### 3.5 `dataset list-shards` / `list`

```sh
packfs dataset list-shards [--dataset-db=./dataset.db] [--state=planned|packed|failed]
packfs dataset list [--dataset-dir=DIR] [--name=...] [--status=building|built]
```

- 只读；`list-shards` 供调度器领取任务。
- `list` 默认扫描当前目录；输出 UID/名称/状态/文件数/shard 数。

## 4. arcset 元数据面

### 4.1 `arcset create`

```sh
packfs arcset create --name=NAME --target-root=DIR \
  --ec=K[+M] [--groups=N] [--layout=raid3|raid5] \
  [--partition-width=2] [--seq-width=3] \
  --partition-capacity=BYTES [--shard-max-bytes=N]
```

- 参数与容量模型见 [arcset-lifecycle.md](arcset-lifecycle.md) §1。
- `partition_count = group_count × (k+m)`，必须 ≤ `10^partition_width - 1`。
- 写 PG `t_arcset`，`status=defined`。
- 当前 `--target-root` 直接指定 arcset 工作目录并写入 `current_path`；`$STORE_ROOT/arcsets/<arcset_key>` 固定目录仍是目标能力。

### 4.2 `arcset append`

```sh
packfs arcset append --id=ID [--dataset-db=./dataset.db] [--dataset-key=KEY]
```

- 读取 dataset SQLite 的计划；不要求 `status=built`，`building` 也可以 append。
- 校验 `format` / `compress` / `shard_max_bytes` 与 arcset 一致。
- 写 PG `t_dataset_ref` / `r_arcset_dataset_ref`，分配 `dataset_key` / `append_order`。
- **不构建 shard、不冻结 SQLite**；冻结由 `dataset mark-built` 完成。
- arcset 处于 `building/ec` 时返回 busy；`completed` 时回到 `building/data`。

### 4.3 `arcset import-shard`

```sh
packfs arcset import-shard --id=ID --dataset-uid=UID --dataset-seq=N \
  [--metadata-dir=DIR]
```

- 逐 shard 登记 arcset DATA placement 和副本；不移动文件。
- 按 `(append_order, dataset_seq)` 顺序处理；只接受下一个期望的 `dataset_seq`，乱序返回 busy/错误。
- 分配 `partition`/`group_no`/`stripe_seq`/`pos`；优先复用 PAD。
- 若目标位置已有 PAD，替换 PAD 行；删除该 stripe 的 EC 行；置 `parity_degraded=true`。
- 写 PG `t_shard(DATA)` + `t_shard_replica`；幂等。

### 4.4 `arcset import-data`

```sh
packfs arcset import-data --id=ID [--dataset-uid=UID]
```

- 批量对账/补漏：按顺序扫描数据集已 packed shard，补写缺失的 DATA placement。
- 不移动文件；不生成 EC。
- 用于同步流程和故障修复；与 `import-shard` 共享 placement 逻辑。

### 4.5 `arcset import-ec`

```sh
packfs arcset import-ec --id=ID --metadata-dir=DIR
```

- 消费 `shard ec` / `shard pad` 的 `shards.tsv` + `replicas.tsv`。
- 登记大小、checksum 和副本元数据；EC 文件存在性与 SHA 由后续 `shard verify` / 恢复流水线校验。
- 不生成 shard 文件；不改变 `status`。完成由 `arcset complete` 显式设置，validate 不直接置 completed。

### 4.6 `arcset add-replica` / `remove-replica`

```sh
packfs arcset add-replica --id=ID --metadata-dir=DIR
packfs arcset remove-replica --id=ID --partition=P --stripe-seq=S --pos=P --kind=... [--node=...] [--root=...]
```

- 交接后副本登记/删除；只写 PG。

### 4.7 `arcset validate`

```sh
packfs arcset validate --id=ID [--group=0] --stripe-seq=N
```

- 只校验一个 stripe 的 DATA 位置；`--group` 缺省 0，`--stripe-seq` 必填。
- DATA：存在、大小、SHA-256；PAD：存在、大小=0；不读 EC，不做 RS。
- 没有 `--stage`，没有 `--ec-chunk-size`，没有整个 arcset 模式；全量由外部按 stripe 循环。
- 失败返回失败 shard 数量和位置；成功 `failed=0`。
- 不更新全局 `status`/`health`；`completed` 由 `arcset complete` 显式设置。
- EC 校验属于恢复流水线：按需取回 EC，用 `shard verify --checksum` 校验，集齐 k 个 survivor 后恢复。
- 语义见 [validate.md](validate.md)。

### 4.8 `arcset recover`

```sh
packfs arcset recover --id=ID [--group=0] --stripe-seq=N \
  [--ec-chunk-size=8MiB] [--output-dir=DIR] [--metadata-out=DIR]
```

- 以单个 stripe 的 k+m 位置为基本单元，参数与 `arcset validate` 对齐；`--group` 缺省 0，`--stripe-seq` 必填。
- 先对 k+m 位置做 DATA/EC SHA 和 PAD 大小校验，选出 k 个有效 survivor；无效 DATA 不作为 survivor。
- 一次读取 k 个 survivor，重建该 stripe 所有坏 DATA；输出 SHA 与元数据不一致时不发布。
- 只重建 DATA；EC 修复走 `shard ec --group/--stripe-seq` + `arcset import-ec`。
- 不写 PG；输出 `shards.tsv` + `replicas.tsv`，由 `arcset import-shard --metadata-dir` 导入。
- 不更新全局 `status`/`health`。

### 4.9 `arcset complete`

```sh
packfs arcset complete --id=ID
```

- 只读 PG 元数据，不读 shard 文件，不计算 SHA。
- 检查布局完整性：
  - 至少一个 stripe；每个 dataset 的 DATA 行数与 relation 的 `shard_count` 一致；
  - DATA 行有 `sha256` 和 group/stripe/pos；
  - `m>0` 时每个 stripe 的 k+m 个位置齐全，DATA/EC 的 `sha256` 非空，PAD 的 `file_size=0`；
  - `m=0` 时只检查现有 DATA 行，不要求最后一个 stripe 填满。
- 成功后置 `status=completed`、`build_phase=none`；不修改 `health`、`parity_degraded`。
- `m>0` 且 EC 行不完整时直接报错；已 `completed` 时幂等返回。
- `completed` 表示“布局完整、可导出”，不表示全量 SHA/EC 校验通过。

### 4.10 `arcset expand`

```sh
packfs arcset expand --id=ID --add-groups=N
```

- 增加 `group_count` 和 partition；不改变已有 shard、layout。
- 新 `partition_count` 不得超过 `partition_width` 上限。

### 4.11 `arcset export`

```sh
packfs arcset export --id=ID [--target-root=DIR]
```

- 从 PG 生成 `arcset.json`；要求 `status=completed`。
- 不复制 dataset SQLite；不改变状态；可重复执行。
- export 是快照，不是验收：manifest 原样带出 `health` / `parity_degraded`，下游自行决定是否接收。
- 不对 shard 文件做存在性、SHA 或 EC 校验。

### 4.12 `arcset list` / `show`

- 查询 PG；输出 status/build_phase/health、容量、dataset relation、stripe 完成度。

## 5. DB 字段

### 5.1 dataset SQLite

完整 DDL 见 [`build/sqlite/dataset_schema.sql`](../../build/sqlite/dataset_schema.sql)。

| 表 | 关键字段 |
|----|----------|
| `t_dataset` | `id`、`uid`、`name`、`status`、`metadata`、`current_path` |
| `t_file` | `id`、`file_path`、`file_size`、`metadata`、`sha256`、`dataset` |
| `t_shard` | `id`、`dataset`、`seq`、`type=DATA`、`logical_path`、`state`、`file_size`、`sha256`、`metadata`、`last_check` |
| `t_shard_replica` | `shard`、`kind`、`node_ip`、`root`、`rel_path`、`state`、`priority`、`metadata`、`last_check` |
| `t_segment` | `offset`、`size`、`csize`、`shard`、`file`、`file_offset`、`file_size` |

- `t_shard.state`：`planned` / `packing` / `packed` / `failed`。
- `t_shard.logical_path` 为 dataset 规范相对路径（通常 `<shard_name>`）。
- 冻结在 `dataset mark-built` 完成；之后只读。

### 5.2 PostgreSQL

| 表 | 关键字段 |
|----|----------|
| `t_dataset_ref` | `uid`、`name`、`sqlite_path`、`metadata` |
| `t_arcset` | `name`、`metadata`、`status`、`build_phase`、`health`、`parity_degraded` |
| `r_arcset_dataset_ref` | `arcset`、`dataset_ref`、`dataset_key`、`append_order` |
| `t_shard` | `arcset`、`dataset_ref`、`dataset_key`、`seq`（dataset 序号）、`type`、`logical_path`、`partition`、`group_no`、`stripe_seq`、`pos`、`file_size`、`sha256`、`metadata` |
| `t_shard_replica` | `shard`、`kind`、`node_ip`、`root`、`rel_path`、`state`、`priority`、`metadata` |

- PG 的 `t_shard` 只保存 arcset 层；EC/PAD 的 `dataset_ref` 为空。
- `logical_path` 为 arcset 规范相对路径（`<partition>/<logical_name>`）。
- DATA 的 `file_size` / `sha256` 是 dataset 快照。

arcset metadata：

| key | 说明 |
|-----|------|
| `ec` | `"8+4"`；无 EC 为 `"8+0"` |
| `group_count` | 分区组数 |
| `layout` | `raid3` / `raid5` |
| `partition_width` | 默认 2，最大 3 |
| `seq_width` | 默认 3，最大 5 |
| `partition_capacity` | 单分区容量 |
| `data_capacity` / `raw_capacity` | 规划容量 |
| `format` / `compress` / `shard_max_bytes` | 首次 append 继承 |
| `shard_count` / `total_bytes` | 统计 |

## 6. 状态矩阵

### dataset

```text
create(plan) ──> building ──mark-built──> built + frozen
```

- `shard pack` / `dataset import-shard` 在 `building` 执行。
- `dataset mark-built` 要求全部 shard packed；置 `built` 并冻结。

### arcset

| 命令 | defined | building/data | building/ec | completed |
|------|:--:|:--:|:--:|:--:|
| append | ✅ | ✅ | busy | ✅（回 building/data） |
| import-shard / import-data | — | ✅ | — | — |
| import-ec | — | ✅ | ✅ | — |
| validate | — | ✅ | ✅ | ✅ |
| complete | — | ✅（m=0 或 EC 已导入） | ✅ | ✅（幂等） |
| expand | ✅ | ✅ | ✅ | ✅ |
| export | — | — | — | ✅ |

- `shard ec`/`shard pad`/`shard recover`/`arcset recover` 是数据命令，不改变状态；`import-ec` 写 EC 元数据。`validate` 只报告 stripe DATA 结果，不改变全局状态。
- `complete` 只做元数据完整性检查并置 `status=completed`、`build_phase=none`；不读文件、不更新 `health`/`parity_degraded`。
- 同一 arcset 的控制面元数据写操作由 router 串行；packfs 不内置 arcset 锁。

## 7. 实现顺序

1. dataset SQLite schema：`logical_path`、`state`、`t_shard_replica`。
2. `dataset create` 计划化：写 `t_file` + `t_shard(planned)` + `t_segment`，默认 `./dataset.db`。
3. `shard pack` + `dataset import-shard` + `dataset mark-built`。
4. PG schema：`logical_path`、`t_shard_replica`、索引约束。
5. `arcset append` 允许 `building`，取消冻结。
6. `arcset import-shard` / `import-data`（只写 placement，不移动文件）。
7. `shard path` / `shard copy` / `shard verify`。
8. `shard ec` / `shard pad` + `arcset import-ec`。
9. `shard recover` + 元数据导入。
10. `arcset complete` 元数据完整性检查与 `completed` 转换。
11. 删除旧命令，更新 `examples/astro/` 与 WebUI/API。

## 8. 待定

1. `t_dataset_ref.sqlite_path` 是否保留绝对路径，还是由 `$STORE_ROOT` + `dataset_key` 推导。
2. 数据面命令是否额外支持 `--task-file`，供无 DB 权限的数据节点使用。
3. 全量 stripe 校验结果如何汇总并更新 `health`（是否新增 `arcset update-health`）。
4. 对象存储/离线介质取回后的 staging 副本是否写 `t_shard_replica`。
5. 跨 arcset 迁移（dataset 从一个 arcset 移到另一个）是否纳入后续版本。
