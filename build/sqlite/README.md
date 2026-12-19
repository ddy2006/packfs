# dataset SQLite schema

本目录的 [`dataset_schema.sql`](dataset_schema.sql) 定义单个 dataset 的本地元数据。每个 dataset 一个 SQLite 文件，默认文件名为 `<dataset_uid>.db`。

> 表结构按 [docs/design/objects.md](../../docs/design/objects.md) 实现：`t_shard.state` 只允许 `planned` / `packed`。
>
> **2026-12 checksum 变更**：`t_file` / `t_shard` 的 `sha256` 已改为 `checksum`（BLAKE3-256）。当前尚未生产发布，baseline 直接修改、无迁移；2026-12-12 之前创建的 dataset.db 必须重建。

## 1. 作用与边界

- dataset SQLite 是 file → segment → DATA shard 计划和构建结果的权威来源。
- 只保存 DATA shard；EC/PAD 属于 arcset 层，保存在 PostgreSQL。
- 不保存 arcset 表；dataset 加入 arcset 后，跨库关系由 PostgreSQL 的 `t_dataset_ref` / `r_arcset_dataset_ref` 维护。
- 没有跨库外键。dataset SQLite 与 PostgreSQL 通过 `t_dataset.uid` 做逻辑关联。
- 本 schema 的源文件是 `build/sqlite/dataset_schema.sql`；`internal/db/dataset_schema.sql` 是嵌入副本，修改时必须同步。
- `dataset mark-built` 后 SQLite 被置为只读（文件权限 `0444`），状态仍为 `built`；没有单独的 `frozen` 状态。

## 2. 表关系

```text
t_dataset 1──N t_file
    │             │
    │             └──N t_segment N──1 t_shard
    └──1──N t_shard 1──N t_shard_replica
```

一个 SQLite 文件通常只包含一个 dataset（`t_dataset` 一行）。`t_file`、`t_shard`、`t_segment` 都通过本地自增 ID 关联。

## 3. 表字段

### 3.1 `t_dataset`

dataset 的本地身份、状态和配置。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `INTEGER` | 主键、自增 | 本地 dataset ID；只在当前 SQLite 有效，不用于跨库引用 |
| `uid` | `TEXT` | `NOT NULL`、`UNIQUE` | dataset 全局身份（UUID 字符串）；与 PG `t_dataset_ref.uid` 对应 |
| `name` | `TEXT` | `NOT NULL` | 展示名称；默认取源目录最后一段；没有唯一约束，不是身份 |
| `status` | `TEXT` | `NOT NULL DEFAULT 'building'`，取值 `building/built` | dataset 生命周期状态 |
| `metadata` | `JSON` | `NOT NULL DEFAULT '{}'` | 配置和统计扩展，见 §4 |
| `current_path` | `TEXT` | 可空 | 源目录绝对路径；创建时写入 |
| `comment` | `TEXT` | 可空 | 备注 |

说明：

- `uid` 是跨 SQLite/PostgreSQL 的唯一稳定键。
- `name` 可能重复，不能用来关联 PG 或 shard。
- `dataset mark-built` 将所有 DATA shard 校验通过后把 `status` 置为 `built`，并冻结 SQLite。

### 3.2 `t_file`

dataset 中的原始文件清单。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `INTEGER` | 主键、自增 | 本地文件 ID；`t_segment.file` 引用它 |
| `file_path` | `TEXT` | `NOT NULL` | 相对于 dataset 源根的路径 |
| `file_size` | `BIGINT` | 可空 | 原始文件大小（字节） |
| `metadata` | `JSON` | 可空 | 文件扩展信息；当前写入 `ctime`、`mtime` |
| `checksum` | `TEXT` | 可空 | 原始文件 BLAKE3 |
| `dataset` | `INTEGER` | `NOT NULL`，外键 `t_dataset(id)`，级联删除 | 所属 dataset |

索引：`idx_t_file__dataset(dataset)`。

### 3.3 `t_shard`

dataset 层的 DATA shard 计划和构建结果。一个 shard 由多个 segment 组成。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `INTEGER` | 主键、自增 | 本地 shard ID；`t_segment.shard`、`t_shard_replica.shard` 引用它 |
| `dataset` | `INTEGER` | `NOT NULL`，外键 `t_dataset(id)`，级联删除 | 所属 dataset |
| `seq` | `INTEGER` | `NOT NULL`，`UNIQUE(dataset, seq)` | dataset 内的 shard 序号，0-based |
| `type` | `TEXT` | `NOT NULL DEFAULT 'DATA'`，仅允许 `DATA` | dataset 层只有 DATA shard |
| `logical_path` | `TEXT` | `NOT NULL` | shard 在 dataset shard 根下的相对路径，通常是 `0000.<format>` |
| `state` | `TEXT` | `NOT NULL DEFAULT 'planned'`，取值 `planned/packed` | 构建状态；`mark-built` 要求全部为 `packed` |
| `file_size` | `INTEGER` | 可空 | 实际 shard 文件大小；打包后写入 |
| `checksum` | `TEXT` | 可空 | 实际 shard 文件 BLAKE3 checksum；打包后写入 |
| `metadata` | `JSON` | 可空 | shard 扩展信息 |
| `last_check` | `DATETIME` | 可空 | 最近一次校验时间 |

约束与索引：

- `UNIQUE(dataset, seq)`：dataset 内序号唯一。
- `ux_t_shard_logical(dataset, logical_path)`：dataset 内逻辑路径唯一。
- `idx_t_shard__dataset(dataset)`。

### 3.4 `t_shard_replica`

DATA shard 的构建期物理副本。`dataset mark-built` 时清空；冻结后的旧残留记录读取时忽略。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `INTEGER` | 主键、自增 | 副本主键 |
| `shard` | `INTEGER` | `NOT NULL`，外键 `t_shard(id)`，级联删除 | 所属 DATA shard |
| `kind` | `TEXT` | `NOT NULL`，取值 `global/node/object` | 副本类型：全局目录、计算节点、对象存储 |
| `node_ip` | `TEXT` | 可空；`kind='node'` 时必填 | 计算节点 IP |
| `root` | `TEXT` | `NOT NULL DEFAULT ''` | `global` 为目录；`node` 为节点绝对路径；`object` 为对象存储规范根（POSIX 映射路径或 URI） |
| `rel_path` | `TEXT` | `NOT NULL DEFAULT ''` | 相对根的路径或对象 key；为空表示与 `t_shard.logical_path` 相同 |
| `state` | `TEXT` | `NOT NULL DEFAULT 'online'`，取值 `online/offline/staging` | 副本可读状态；`offline` 不直接读 |
| `priority` | `INTEGER` | `NOT NULL DEFAULT 0` | 读取优先级，数值小优先 |
| `metadata` | `JSON` | `NOT NULL DEFAULT '{}'` | 副本扩展信息 |
| `last_check` | `DATETIME` | 可空 | 最近一次校验时间 |

约束与索引：

- 检查约束：`kind <> 'node' OR node_ip IS NOT NULL`。
- `ux_t_shard_replica_key(shard, kind, COALESCE(node_ip,''), root, rel_path)`：同一物理副本幂等。
- `ix_t_shard_replica_shard(shard, priority)`：按 shard 取可读副本。
- `ix_t_shard_replica_kind_root(kind, root)`：按存储类型/根查询。

当前实现：`global`/`node` 按文件读取；`object` 的 POSIX 映射路径按文件读取，URI 形式返回 NEED_STAGE，由下游映射/取回；`offline` 副本类型已移除，磁带/离线位置由 exastore 管理。

### 3.5 `t_segment`

文件在 shard 内的片段映射。FUSE 读取和 unpack 依赖本表。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `INTEGER` | 主键、自增 | segment 主键 |
| `offset` | `BIGINT` | 可空 | 在 shard 文件中的起始偏移 |
| `size` | `BIGINT` | 可空 | 片段在 shard 中的大小（未压缩数据大小） |
| `csize` | `BIGINT` | 可空 | 片段压缩后大小；未压缩时通常等于 `size` |
| `shard` | `INTEGER` | `NOT NULL`，外键 `t_shard(id)`，级联删除 | 所属 shard |
| `file` | `INTEGER` | `NOT NULL`，外键 `t_file(id)`，级联删除 | 对应的原始文件 |
| `file_offset` | `BIGINT` | 可空 | 片段在原始文件中的起始偏移 |
| `file_size` | `BIGINT` | 可空 | 原始文件大小 |

索引：`idx_t_segment__file(file)`、`idx_t_segment__shard(shard)`。

## 4. `t_dataset.metadata` 常用键

`metadata` 是 JSON，不是 schema 强约束。当前代码写入的常用键如下。

| 键 | 含义 |
|----|------|
| `num_files` | 扫描到的文件数 |
| `total_bytes` | 扫描到的原始文件总字节数 |
| `format` | shard 格式：`bin` / `tar` / `iso` |
| `compress` | 压缩方式：空、`zstd`、`xz`、`segment:zstd`、`segment:xz` |
| `shard_max_bytes` | 单个 shard 的目标大小上限；`dataset create` 必填且 > 0，加入 arcset 时还必须与 arcset 一致 |
| `shard_root` | DATA shard 输出根目录的绝对路径 |
| `group_regex` | 文件分组正则 |
| `group_index` | 分组捕获组编号 |
| `group_size` | 每组最大文件数；0 表示不限制 |
| `shard_count` | 计划或已构建的 DATA shard 数量 |

`default_root` 在固定目录 create 时写入 dataset metadata；`node_root` 仍属于目标设计，尚未写入。当前定位主要使用 `shard_root` / `current_path`。

## 5. 与 PostgreSQL 的交接

1. `dataset create` 只写计划：`t_dataset`、`t_file`、`t_shard(state=planned)`、`t_segment`。
2. `shard pack` 生成 shard 文件和元数据，不写 SQLite。
3. `dataset import-shard` 写 `t_shard.state=packed`、大小、checksum 和构建期 `t_shard_replica`。
4. `dataset mark-built` 校验全部 DATA shard，清空 SQLite 构建期 `t_shard_replica`，置 `status=built`，冻结 SQLite。
5. `arcset append` 把 `uid`、`name`、`sqlite_path` 和 metadata 快照写入 PG；不冻结 SQLite。
6. `arcset import-data-shard` 只写 PG `t_shard` placement；不自动写副本记录。dataset 定稿后 SQLite 副本记录已清空，定位按规范路径回退。

## 6. 相关文档

- 两层存储与跨库顺序：[`../../docs/design/storage-architecture.md`](../../docs/design/storage-architecture.md)
- shard 定位与副本模型：[`../../docs/design/shard-location.md`](../../docs/design/shard-location.md)
- 命令语义：[`../../docs/design/commands-db.md`](../../docs/design/commands-db.md)
- PostgreSQL schema：[`../postgres/README.md`](../postgres/README.md)
