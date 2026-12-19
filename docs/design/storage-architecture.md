# 两层数据库架构

> 目标：dataset 元数据本地化、不可变；arcset 元数据全局化、可查询。两层之间不做外键，只做逻辑引用。
> 本文是 [commands-db.md](commands-db.md)、[arcset-lifecycle.md](arcset-lifecycle.md)、[fuse.md](fuse.md) 的存储基础；EC 大文件处理见 [ec-streaming.md](ec-streaming.md)。
>
> 2026-12 起，固定目录、逻辑 shard/物理副本、定位与增量构建以 [shard-location.md](shard-location.md) 为准；本文描述两层存储总览和跨库操作。命令细节见 [commands-db.md](commands-db.md)。

## 1. 分层

| 层 | 存储 | 内容 | 生命周期 |
|----|------|------|----------|
| dataset 层 | 每个 dataset 一个 SQLite 文件 | `t_dataset`、`t_file`、`t_segment`、`t_shard`（仅 DATA）、`t_shard_replica`、应用自定义表 | `dataset create` 生成计划；`dataset mark-built` 后冻结；只读 |
| 全局摘要层 | 全局 PostgreSQL | `t_dataset_ref`（dataset 摘要）、`t_dataset_shard_summary`（dataset 级 shard 摘要） | 随 `dataset create` / `import-shard` / `mark-built` / `arcset append` 更新 |
| arcset 层 | 全局 PostgreSQL | `t_arcset`、`r_arcset_dataset_ref`、`t_stripe`、`t_shard`（DATA/EC/PAD）、`t_shard_replica` | 随 arcset 构建、导入、校验、恢复、扩容变化 |
| 挂载状态 | 本机 OS 挂载表 | — | 不持久化；`t_fs_mount` 废弃；dataset SQLite 只读 |

- dataset SQLite 是 file → segment → DATA shard 计划和构建结果的权威来源。
- PG 是 arcset 布局、DATA/EC/PAD 清单、副本、容量与健康状态的权威来源。
- 两边都有 `t_shard`，但语义不同：dataset 层是打包计划和构建结果；arcset 层是放置后的逻辑 shard。
- PG 的归属是 `arcset → stripe → shard`：`t_shard` 只引用 `t_stripe`，不再直接引用 `t_arcset`；对象模型见 [objects.md](objects.md)。
- 没有跨库外键；逻辑键是 `dataset_uid` 和 `seq`（在本文中 dataset 内序号写 `dataset_seq`）。
- 一个 dataset 只加入一个 arcset；需要第二份归档时重新创建 dataset。

## 2. 身份与路径

- `dataset_uid`：本地生成 UUID；写入 dataset SQLite 的 `t_dataset.uid`，PG 的 `t_dataset_ref.uid` 与之对应。
- dataset SQLite：默认当前目录的 `./dataset.db`；设置 `PACKFS_STORE_ROOT`/`--store-root` 时，`dataset create` 使用固定目录；`--dataset-db` 可覆盖。
- 固定目录模式：`$STORE_ROOT/datasets/<dataset_key>/dataset.db`；`shard/`、`logs/`、`tmp/` 是 dataset 目录下的相对目录。create 默认路径和发现链路已实现，`node_root` 仍待补。
- `dataset_key`：缺省 `ds<UID 去连字符后的前 8 位>`；显式 `--dataset-key` 优先；冲突直接报错。
- SQLite 内的 `t_dataset.id`、`t_shard.id` 只在本地有效，不用于跨库引用。
- PG 的 DATA shard 逻辑键：`(dataset_ref, seq)`；`seq` 来自 dataset SQLite。归属 arcset 由 `t_stripe.arcset` 表达。
- `t_dataset_ref.sqlite_path` 记录 dataset SQLite 路径；后续可由 `$STORE_ROOT` + key 推导，待定。

## 3. 生命周期

```text
dataset SQLite:  building ──shard pack/import──> built + frozen
                    ▲                              │
                    └──── arcset append 不冻结 ────┘
```

- `dataset create` 只写计划：`t_file`、`t_shard(state=planned)`、`t_segment`；`status=building`；配置 PG 时同时登记 `t_dataset_ref` 与 `t_dataset_shard_summary`。
- `shard pack` + `dataset import-shard` 逐个生成并登记 packed shard；可以异步、并行；配置 PG 时增量更新 shard 摘要和 dataset 聚合字段。
- `dataset mark-built` 校验全部 packed，置 `status=built`，冻结 SQLite；配置 PG 时同步 `built`、`build_completed_at` 与最终摘要。
- `arcset append` 只注册 dataset 计划，不要求 `built`，不冻结 SQLite；配置 PG 时复用/补登记 dataset 摘要。
- 数据集实际读取操作（unpack/copy、FUSE 读取等）单调更新 PG `last_access_at`；列表/检索/`shard path`/verify/fsck 不更新。
- dataset SQLite 中的应用自定义表保持原样，不因 schema 检查、冻结或同步删除；其可检索摘要随 `t_dataset.metadata` 同步到 PG，明细仅留在 SQLite。
- 不记录 relation 的 registered/absorbed 状态；`arcset t_shard` 中 DATA 行是否存在表示该 shard 是否已交接。

## 4. dataset SQLite schema

完整 DDL 见 [`build/sqlite/dataset_schema.sql`](../../build/sqlite/dataset_schema.sql)。

| 表 | 关键字段 | 说明 |
|----|----------|------|
| `t_dataset` | `id`、`uid`、`name`、`status`、`metadata`、`current_path` | `id` 仅本地；`uid` 全局唯一；`status` 为 `building` / `built` |
| `t_file` | `id`、`file_path`、`file_size`、`metadata`、`checksum`、`dataset` | 原始文件清单 |
| `t_shard` | `id`、`dataset`、`seq`、`type=DATA`、`logical_path`、`state`、`file_size`、`checksum`、`metadata` | 打包计划与结果；`state=planned/packed`；`packing` / `failed` 不是持久状态 |
| `t_shard_replica` | `shard`、`kind`、`node_ip`、`root`、`rel_path`、`state`、`priority`、`metadata` | 构建期副本；仅 `mark-built` 前使用，定稿清空 |
| `t_segment` | `offset`、`size`、`csize`、`shard`、`file`、`file_offset`、`file_size` | shard 内片段 |

- `t_shard.logical_path` 为 dataset 规范相对路径，通常为 `<shard_name>`。
- `t_shard_replica` 记录构建期 `global`/`node`/`object` 位置；`dataset mark-built` 时清空，冻结后的旧残留记录读取时忽略。
- `t_dataset.metadata` 记录 `create_time`、`num_files`、`total_bytes`、`checksum_algo`、`format`、`compress`、`shard_max_bytes`（必填且 > 0）、`shard_root`、`shard_count`、`build_completed_at`；应用扩展摘要（如 `extensions.custom_indexes`）也放在 metadata 中。dataset 内顺序由 `t_shard.seq` 决定，不再有排序字段。
- `t_file.metadata` 记录 `file_mode`、`ctime`、`mtime`；`t_segment` 字段为 `offset`、`size`、`csize`、`shard`、`file`、`file_offset`、`file_size`。
- 冻结通过文件权限与只读连接实现；`status` 保持 `built`，不新增 frozen 状态。
- 冻结后不再写入 dataset SQLite。

## 5. PostgreSQL schema

完整 DDL 见 [`build/postgres/arcset_schema.sql`](../../build/postgres/arcset_schema.sql)（v1 baseline）；后续版本在 `internal/db/postgres_migrations/`，用 `packfs db migrate` 应用。

| 表 | 关键字段 | 说明 |
|----|----------|------|
| `t_dataset_ref` | `id`、`uid`、`name`、`sqlite_path`、`status`、`format`、`compress`、`shard_max_bytes`、`num_files`、`total_bytes`、`shard_count`、`shard_bytes`、`metadata`、`create_time`、`build_completed_at`、`last_access_at` | 全局 dataset 身份与检索摘要；`metadata` 合并写入并保留扩展键 |
| `t_dataset_shard_summary` | `dataset_ref`、`seq`、`logical_path`、`file_size`、`checksum`、`state` | dataset 级 shard 摘要；不是 arcset placement |
| `t_arcset` | `id`、`name`、`metadata`、`status`、`health` | arcset 参数与状态；`status` 只有 `building` / `completed`；`build_phase` / `parity_degraded` 查询时由 stripe 派生 |
| `r_arcset_dataset_ref` | `arcset`、`dataset_ref`、`dataset_key`、`append_order` | `UNIQUE(dataset_ref)` 保证一 dataset 一 arcset |
| `t_stripe` | `id`、`arcset`、`group_no`、`stripe_seq`、`padded_size`、`ec_state`、`metadata` | 一等 stripe 对象；每个 arcset 的 placement 子对象 |
| `t_shard` | `stripe`、`dataset_ref`、`dataset_key`、`seq`、`type`、`logical_path`、`partition`、`pos`、`file_size`、`checksum` | DATA/EC/PAD 布局与快照；归属 stripe |
| `t_shard_replica` | `shard`、`kind`、`node_ip`、`root`、`rel_path`、`state`、`priority`、`metadata` | arcset 层临时/额外副本；`complete` 清空 |
| `t_fs_mount` | `mount_point`、`type`、`dataset_uid`、`arcset` | 已废弃；新 fs 不写入 |

索引与约束：

- `t_stripe UNIQUE(arcset, group_no, stripe_seq)`
- `t_shard UNIQUE(stripe, pos)`
- `t_shard UNIQUE(stripe, logical_path)`
- `t_shard UNIQUE(dataset_ref, seq) WHERE type='DATA'`；dataset 只能属于一个 arcset，由关系表保证
- `UNIQUE(dataset_ref)`、`UNIQUE(arcset, dataset_key)`、`UNIQUE(arcset, append_order)`（关系表）
- `t_dataset_shard_summary PRIMARY KEY (dataset_ref, seq)`、`UNIQUE (dataset_ref, logical_path)`
- `t_shard_replica` 按 `(shard, kind, node_ip, root, rel_path)` 幂等
- `(arcset, logical_path)` 的全局唯一性由命名规则 + 导入校验保证；如需 DB 强制，可在 `t_shard` 保留不可变 `arcset` 冗余列，仅用于唯一索引

说明：

- PG 不保存 `t_file` / `t_segment` 或自定义索引明细。
- `t_dataset_ref.metadata` 同步 dataset SQLite metadata 快照（合并写入）；PG 只保存可检索摘要，不复制应用自定义表。
- `t_dataset_shard_summary` 与 arcset 层 `t_shard` 分层：未加入 arcset 的 dataset 也有摘要行；DATA 加入 arcset 后两者通过 `(dataset_ref, seq)` 逻辑关联，EC/PAD 只存在于 `t_shard`。
- `t_arcset.metadata` 记录 `create_time`、`ec`、`group_count`、`layout`、`partition_width`、`seq_width`、`partition_capacity`、`shard_max_bytes`、`stripes_per_group`、`data_capacity` / `raw_capacity`、`total_bytes` / `shard_count` / `sum_bytes` / `net_bytes`。`stripes_per_group = floor(partition_capacity / shard_max_bytes)`，创建时写入，placement 只读该值；`data_capacity = k × group_count × stripes_per_group × shard_max_bytes`（逻辑容量），`raw_capacity = (k+m) × group_count × partition_capacity`（物理规划）。
- `t_shard.metadata` 记录 `padded_size`、`original_size`、`data_bytes`；DATA 的 `original_size` / `padded_size` 供 EC 编码、恢复和 PAD 使用。
- DATA shard 的 `file_size` / `checksum` 是从 dataset SQLite 复制的快照，供 manifest、容量汇总和下游校验。
- `missing` / `corrupt` 由 `shard verify` / `stripe validate` 的逐 shard 结果表达；arcset `health` 的更新由外部编排处理。
- `used_capacity` 按已写入的 `t_shard.file_size` 聚合；PAD 为 0；查询按 `t_stripe.arcset` join。
- EC/PAD 的 `dataset_ref` 为空；条带序号由所属 `t_stripe` 表达。
- `t_stripe.ec_state`：`none` / `pending` / `ready` / `stale`；`t_arcset.build_phase` / `parity_degraded` 查询时由它派生，不落库。

## 6. 跨库操作顺序

### dataset 构建

1. `dataset create`：写 `t_file` + `t_shard(planned)` + `t_segment`，`status=building`；配置 PG 时登记 `t_dataset_ref` 与 planned shard 摘要。
2. `shard pack`：按 `(dataset, dataset_seq)` 生成 shard 文件，输出元数据；不写库。
3. `dataset import-shard`：写 `state=packed`、大小、checksum、构建期 `t_shard_replica`；只写 SQLite（`building` 阶段）；配置 PG 时更新对应 shard 摘要和聚合字段。
4. `dataset mark-built`：校验全部 packed 与构建期副本，清空 SQLite 副本记录，置 `built`，冻结 SQLite；配置 PG 时同步最终摘要（含 `build_completed_at` 和 metadata 扩展摘要）。

### arcset append

1. 读取 dataset SQLite，允许 `status=building` 或 `built`。
2. 在 PG 写 `t_dataset_ref`（复用已有登记，若首次则创建）与 `r_arcset_dataset_ref`；分配 `dataset_key` / `append_order`；同步 dataset 与 shard 摘要（历史 dataset 补登记）。
3. 不写 `t_shard`，不移动文件，不冻结 dataset SQLite。
4. 重试幂等：relation 已存在时返回已有 key。

### arcset DATA 导入

1. `arcset import-data-shard --dataset-uid --dataset-seq`：按 `global_order = 前面 dataset 的 shard_count + dataset_seq` 计算逻辑槽位，创建/复用 `t_stripe`，写入 PG `t_shard(DATA)`；不自动写入默认副本记录；导入顺序任意。
2. 每次只登记一个 shard；全部 shard 的完整性由 `arcset complete` 校验，批量补漏由外部调度器循环调用。若历史 dataset 摘要缺失，在导入时按 `t_dataset_ref.sqlite_path` 补登记。
3. 不移动/复制文件；物理位置仍指向 dataset 根或 node 根；跨节点传输由 `shard copy` 或下游完成。
4. PAD 替换：目标槽位已有 PAD 时替换该行；已有 EC 行或 `ec_state=ready/stale` 时删除该 stripe 的 EC 行并置 `stale`，从未有 EC 则保持 `pending`。

### EC/PAD 导入

1. `stripe ec` / `stripe pad`：生成 EC/PAD 文件和元数据，不写 PG。
2. `arcset import-parity`：校验后写/替换 PG `t_shard(EC/PAD)`；仅非规范/额外副本位置写入 `t_shard_replica`；EC 行齐全后把 stripe `ec_state` 置为 `ready`，只导入 PAD 时保持 `pending`。
3. `stripe validate`：stripe 级 DATA checksum；EC 校验在恢复时按需进行，不更新全局状态。
4. `arcset complete`：检查 stripe/shard 布局完整性，清空该 arcset 的 PG `t_shard_replica`，置 `status=completed`；不读 shard、不改 `health`。之后可 `arcset export`，见 [validate.md](validate.md)。

### 副本迁移

- `shard copy`：只处理当前进程可见的 POSIX 目录（本地盘/共享挂载）；复制后校验大小和 BLAKE3 checksum；成功读取后更新被访问 dataset 的 `last_access_at`。
- `dataset add-replica` / `arcset add-replica`：登记构建期/临时额外副本；dataset 定稿后不可修改 SQLite 副本。
- 不提供 `--move`；复制完成后由外部 `rm` 删除源文件。如需保证可读副本连续，先 `add-replica` 再 `remove-replica`。
- object URI、无共享挂载的远程节点：由下游使用 `shard path` 的输出完成复制/取回，再按文件接口回写临时副本元数据；`offline` 副本类型已移除。

## 7. 一致性、并发与文件移动

- 没有跨库事务；PG `t_shard` 行是 placement 的记录。
- `used_capacity` 按已写入的 `t_shard.file_size` 聚合。
- **控制面串行**：同一 stripe 的 `import-data-shard`、`import-recovered`、`import-parity`、`stripe validate`、`stripe recover`、`complete` 由 router 串行调用；不同 stripe 可以并行。packfs 不内置 arcset 锁。
- **数据面并行**：dataset shard 打包、stripe EC 编码、副本复制可以并行；同一 shard/stripe 的操作必须幂等。
- **不再移动文件**：dataset→arcset 的数据导入只写元数据；物理文件留在原副本，按需复制。
- 重试必须幂等：`(dataset, dataset_seq)`、`(stripe, pos)` 和 `(stripe, logical_path)` 唯一；checksum 可校验；已有行和文件可复用。
- PG 需要独立备份；dataset SQLite 冻结后可直接文件级备份。
- PG 不可用时，已构建 dataset 仍可本地读取；arcset 构建、校验、挂载不可用。

## 8. 挂载

- dataset 挂载：按 `location.ResolveDataset` 解析，构建期 SQLite 副本优先，定稿后使用规范路径（全局文件优先，对象存储其次，已注册时回退 arcset 布局/PG 临时副本）；`fs mount`、`fsck` 和全量 `shard unpack` 均按解析路径读取。dataset SQLite 只读。
- arcset 挂载：读 PG 的 arcset/relation/shard 与临时副本记录，按规范路径回退（DATA 可回退 dataset 规范路径/对象根），再按 `dataset_ref.sqlite_path`（可用 `--dataset-db-dir` 或 `--dataset-db` 覆盖）打开各 dataset SQLite 的 file/segment；跨库在应用层 join。
- 挂载不写数据库；`fs mount` / `fs umount` / `fs list` 以本机 OS 挂载表为准。dataset 挂载不依赖 PG；arcset 挂载需要 PG。
- 读取缺失 shard 返回 `ENOENT`；详见 [fuse.md](fuse.md)。

## 9. 待确认

1. PG 的部署/备份/高可用方案。
2. `t_dataset_ref.sqlite_path` 是否改为由 `$STORE_ROOT` + `dataset_key` 推导。
3. TBD：staging 副本是否写 `t_shard_replica(state=staging)`。
