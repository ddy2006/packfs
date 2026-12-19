# PostgreSQL 元数据 schema

本目录的 [`arcset_schema.sql`](arcset_schema.sql) 定义 packfs 的全局元数据：dataset 摘要与 dataset 级 shard 摘要、arcset 布局和临时/额外副本。dataset 的文件、segment 和 DATA shard 明细仍保存在每个 dataset 自己的 SQLite 中。

> 表结构按 [docs/design/objects.md](../../docs/design/objects.md) 实现：`t_stripe` 是一等对象，`t_shard` 只引用 `stripe`；`t_arcset.status` 为 `building/completed`，`build_phase` / `parity_degraded` 查询时派生。

## Schema 版本

- `arcset_schema.sql` 是 v1 baseline，执行后会写入 `schema_migrations(1, '0001_initial.sql')`。
- 后续迁移放在 `internal/db/postgres_migrations/000N_*.sql`，由 `packfs db migrate` 按版本应用；已应用的版本不会重复执行。
- 新库：先执行 baseline，再执行 `packfs db migrate` 补齐当前版本。
- Docker 镜像只在初始化时执行 baseline；镜像升级后需要再执行 `packfs db migrate`。
- 已有库升级：已发布版本直接执行 `packfs db migrate`；旧库没有 `schema_migrations` 时，会把 v1 当作基线补记。
- **2026-12 checksum 变更**：当前尚未生产发布，baseline 与 `0001_initial.sql` 已直接改为 `checksum`；2026-12-12 之前创建的开发/基准库不会通过 `db migrate` 改名，必须重建数据库或重建 Docker volume。
- **2026-12 dataset 摘要变更**：`t_dataset_ref` 新增摘要列并新增 `t_dataset_shard_summary` 表；当前同样直接修改 baseline/`0001_initial.sql`，已有开发库必须重建。

```sh
PACKFS_PG_URL='postgres://...' packfs db migrate
# {"schema_version":1}
```

## 1. 作用与边界

- PostgreSQL 保存全局 dataset 摘要、dataset 级 shard 摘要、dataset relation、DATA/EC/PAD 布局和临时/额外物理副本。
- 不保存 `t_file` / `t_segment` 或自定义索引明细；这些在 dataset SQLite 中。
- 没有跨库外键。dataset SQLite 与 PostgreSQL 通过 `dataset_uid`（以及 `dataset_seq`）做逻辑关联。
- `build/postgres/arcset_schema.sql` 是 v1 baseline，只用于新库初始化；后续 schema 变更写入 `internal/db/postgres_migrations/000N_*.sql`，并用 `packfs db migrate` 应用。
- `t_fs_mount` 已废弃；新代码不写入，挂载状态以本机 OS 挂载表为准。

## 2. 表关系

```text
t_arcset 1──N t_stripe 1──N t_shard 1──N t_shard_replica
    │
    └──1──N r_arcset_dataset_ref N──1 t_dataset_ref 1──N t_dataset_shard_summary

t_dataset_ref ──(逻辑关联 dataset SQLite)
```

`r_arcset_dataset_ref` 的 `UNIQUE(dataset_ref)` 保证一个 dataset 最多加入一个 arcset；`t_shard` 的 DATA 行指向 `t_dataset_ref`，EC/PAD 行不指向 dataset。arcset 与 shard 没有直接外键，全部经过 `t_stripe`。`t_dataset_shard_summary` 只保存 dataset 级 shard 检索摘要，不是 arcset placement；DATA 加入 arcset 后由 `(dataset_ref, seq)` 与 `t_shard` 逻辑关联。

## 3. 表字段

### 3.1 `t_dataset_ref`

全局 dataset 身份与检索摘要。对应 dataset SQLite 中的 `t_dataset`，同时保存不打开 `dataset.db` 即可检索的摘要字段。配置 PG 时由 `dataset create` 登记，`dataset import-shard` / `dataset mark-built` / `arcset append` 更新；历史 dataset 可用 `dataset register` / `dataset sync` 补登记。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `BIGSERIAL` | 主键 | PostgreSQL 内部主键；只在本库使用 |
| `uid` | `UUID` | `NOT NULL`、`UNIQUE` | dataset 全局身份；与 dataset SQLite 的 `t_dataset.uid` 一致 |
| `name` | `TEXT` | `NOT NULL` | dataset 展示名称；不是唯一键，也不能替代 `uid` |
| `sqlite_path` | `TEXT` | `NOT NULL`、`UNIQUE` | dataset SQLite 的绝对路径；可随部署变化，不作为身份 |
| `status` | `TEXT` | `NOT NULL DEFAULT 'building'`，取值 `building/built` | dataset SQLite 状态快照 |
| `format` / `compress` | `TEXT` | `NOT NULL DEFAULT ''` | shard 格式与压缩方式 |
| `shard_max_bytes` | `BIGINT` | `NOT NULL DEFAULT 0` | dataset 分片大小上界 |
| `num_files` / `total_bytes` | `BIGINT` | `NOT NULL DEFAULT 0` | 原始文件数与总字节数 |
| `shard_count` / `shard_bytes` | `INTEGER` / `BIGINT` | `NOT NULL DEFAULT 0` | DATA shard 数量与物理 shard 总字节数 |
| `metadata` | `JSONB` | `NOT NULL DEFAULT '{}'` | dataset SQLite 元数据快照；合并写入，保留 exastore 扩展键；应用扩展摘要（如自定义索引说明）随 metadata 同步，明细不进入 PG |
| `create_time` | `TIMESTAMPTZ` | `NOT NULL DEFAULT now()` | dataset 创建时间；首次登记时优先取 metadata `create_time` |
| `build_completed_at` | `TIMESTAMPTZ` | 可空 | `dataset mark-built` 完成时间 |
| `last_access_at` | `TIMESTAMPTZ` | 可空 | dataset 级最近实际访问时间；由 `dataset touch-access` 或 packfs 访问操作单调更新 |
| `comment` | `TEXT` | 可空 | 备注 |

索引：`idx_t_dataset_ref_status`、`idx_t_dataset_ref_name`、`idx_t_dataset_ref_create_time`、`idx_t_dataset_ref_last_access_at`。

### 3.1.1 `t_dataset_shard_summary`

dataset 级 shard 摘要，供不打开 `dataset.db` 的列表、筛选和排序使用。它不是 arcset placement；arcset 层 DATA/EC/PAD 布局仍在 `t_shard`。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `dataset_ref` | `BIGINT` | `NOT NULL`，外键 `t_dataset_ref(id)`，级联删除 | 所属 dataset |
| `seq` | `INTEGER` | `NOT NULL`，`CHECK (seq >= 0)` | dataset 内 shard 序号 |
| `logical_path` | `TEXT` | `NOT NULL` | dataset 逻辑路径 `<shard_name>` |
| `file_size` | `BIGINT` | `NOT NULL DEFAULT 0` | 物理 shard 大小（planned 时通常为 0） |
| `checksum` | `TEXT` | `NOT NULL DEFAULT ''` | shard checksum |
| `state` | `TEXT` | `NOT NULL DEFAULT 'planned'`，取值 `planned/packed` | 构建状态 |

约束：`PRIMARY KEY (dataset_ref, seq)`、`UNIQUE (dataset_ref, logical_path)`。索引：`idx_t_dataset_shard_summary_state`。

### 3.2 `t_arcset`

arcset 的生命周期和参数。arcset 是多个 dataset 的 EC 容器。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `BIGSERIAL` | 主键 | arcset 主键；CLI/API 的 `--id` / `arcset_id` |
| `name` | `TEXT` | `NOT NULL`、`UNIQUE` | arcset 名称 |
| `label` | `TEXT` | 可空 | 展示标签 |
| `metadata` | `JSONB` | `NOT NULL DEFAULT '{}'` | arcset 参数和扩展信息，见 §4 |
| `status` | `TEXT` | `NOT NULL DEFAULT 'building'`，取值 `building/completed` | 生命周期主状态；`completed` 表示布局完整、可导出，不是封存，也不代表全量校验通过 |
| `health` | `TEXT` | `NOT NULL DEFAULT 'ok'`，取值 `ok/degraded/failed` | 当前内容健康状态，与 `status` 正交 |
| `current_path` | `TEXT` | 可空 | arcset 目标根目录；创建时写入绝对路径 |
| `last_check` | `TIMESTAMPTZ` | 可空 | 最近一次校验时间 |
| `comment` | `TEXT` | 可空 | 备注 |

索引：`idx_t_arcset_status`、`idx_t_arcset_health`。

### 3.3 `r_arcset_dataset_ref`

arcset 与 dataset 的注册关系，以及 dataset 在 arcset 内的短标识和顺序。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `BIGSERIAL` | 主键 | relation 主键 |
| `arcset` | `BIGINT` | `NOT NULL`，外键 `t_arcset(id)`，级联删除 | 所属 arcset |
| `dataset_ref` | `BIGINT` | `NOT NULL`，外键 `t_dataset_ref(id)`，级联删除 | 关联的全局 dataset 身份 |
| `dataset_key` | `TEXT` | `NOT NULL`，`UNIQUE(arcset, dataset_key)` | dataset 在 arcset 内的短 key；用于 DATA shard 文件名前缀 |
| `append_order` | `INTEGER` | `NOT NULL`，`UNIQUE(arcset, append_order)` | arcset 内的 append 顺序，0-based |

其他约束：`UNIQUE(dataset_ref)`，保证一个 dataset 只加入一个 arcset。

### 3.4 `t_stripe`

条带对象。一个 stripe 属于一个 arcset，拥有 `k+m` 个位置；EC 状态和 `padded_size` 存在这里。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `BIGSERIAL` | 主键 | stripe 主键 |
| `arcset` | `BIGINT` | `NOT NULL`，外键 `t_arcset(id)`，级联删除 | 所属 arcset |
| `group_no` | `INTEGER` | `NOT NULL` | 分区组编号，0-based |
| `stripe_seq` | `INTEGER` | `NOT NULL` | 分区组内条带序号，0-based |
| `padded_size` | `BIGINT` | `NOT NULL DEFAULT 0` | EC 编码使用的补齐大小 |
| `ec_state` | `TEXT` | `NOT NULL DEFAULT 'none'`，取值 `none/pending/ready/stale` | EC 生命周期 |
| `metadata` | `JSONB` | `NOT NULL DEFAULT '{}'` | stripe 扩展信息 |
| `created_at` / `updated_at` | `TIMESTAMPTZ` | `NOT NULL DEFAULT now()` | 创建/更新时间 |

约束：`UNIQUE(arcset, group_no, stripe_seq)`。索引：`idx_t_stripe_arcset`、`idx_t_stripe_ec_state`。

`v_stripe` 提供 `data_count` / `ec_count` / `pad_count`，不把这些计数存入 `t_stripe`。

### 3.5 `t_shard`

arcset 层的逻辑 shard 清单；包含 DATA、EC、PAD 三类。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `BIGSERIAL` | 主键 | shard 主键；API 中的 `shard_id` |
| `stripe` | `BIGINT` | `NOT NULL`，外键 `t_stripe(id)`，级联删除 | 所属 stripe |
| `dataset_ref` | `BIGINT` | 可空，外键 `t_dataset_ref(id)`，级联删除 | DATA 行必填；EC/PAD 为 `NULL` |
| `dataset_key` | `TEXT` | 可空 | DATA 行必填，复制自 relation；EC/PAD 为 `NULL` |
| `seq` | `INTEGER` | 可空 | DATA 在 dataset 内的 shard 序号；EC/PAD 为 `NULL` |
| `type` | `TEXT` | `NOT NULL`，取值 `DATA/EC/PAD` | shard 角色 |
| `logical_path` | `TEXT` | `NOT NULL` | 规范相对路径 `<partition>/<logical_name>`，如 `00/000D-ds3f2a1c9b-0000.tar` |
| `file_size` | `BIGINT` | `NOT NULL DEFAULT 0` | 物理 shard 文件大小；PAD 通常为 0 |
| `checksum` | `TEXT` | 可空 | shard 文件 BLAKE3 checksum |
| `metadata` | `JSONB` | `NOT NULL DEFAULT '{}'` | shard 扩展信息，见 §4 |
| `partition` | `INTEGER` | `NOT NULL` | 分区编号；EC/PAD 也使用 |
| `pos` | `INTEGER` | `NOT NULL`，`>=0` | 条带内位置；`0..k-1` 为 DATA/PAD，`k..k+m-1` 为 EC |
| `last_check` | `TIMESTAMPTZ` | 可空 | 最近一次校验时间 |

检查约束：

- DATA 行必须有 `dataset_ref`、`dataset_key`、`seq`。
- EC/PAD 行必须三者都为空。

唯一索引：

- `UNIQUE(stripe, pos)`：一个 stripe 每个位置最多一个 shard。
- `UNIQUE(stripe, logical_path)`：stripe 内逻辑路径唯一。
- `UNIQUE(dataset_ref, seq) WHERE type='DATA'`：DATA 的 dataset 内序号唯一。

普通索引：`idx_t_shard_stripe`、`idx_t_shard_dataset_ref`、`idx_t_shard_partition`。

### 3.6 `t_shard_replica`

shard 的临时/额外物理副本。规范默认路径不写入；`arcset complete` 清空。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `BIGSERIAL` | 主键 | 副本主键 |
| `shard` | `BIGINT` | `NOT NULL`，外键 `t_shard(id)`，级联删除 | 所属逻辑 shard |
| `kind` | `TEXT` | `NOT NULL`，取值 `global/node/object` | 副本类型：全局目录、计算节点、对象存储 |
| `node_ip` | `TEXT` | 可空；`kind='node'` 时必填 | 计算节点 IP |
| `root` | `TEXT` | `NOT NULL DEFAULT ''` | `global` 为目录；`node` 为节点绝对路径；`object` 为对象存储规范根（POSIX 映射路径或 URI） |
| `rel_path` | `TEXT` | `NOT NULL DEFAULT ''` | 相对根的路径或对象 key；为空表示与 `logical_path` 相同 |
| `state` | `TEXT` | `NOT NULL DEFAULT 'online'`，取值 `online/offline/staging` | 副本可读状态；`offline` 不直接读 |
| `priority` | `INTEGER` | `NOT NULL DEFAULT 0` | 读取优先级，数值小优先 |
| `metadata` | `JSONB` | `NOT NULL DEFAULT '{}'` | 副本扩展信息 |
| `last_check` | `TIMESTAMPTZ` | 可空 | 最近一次校验时间 |

约束与索引：

- 检查约束：`kind <> 'node' OR node_ip IS NOT NULL`。
- `UNIQUE(shard, kind, COALESCE(node_ip,''), root, rel_path)`：同一物理副本幂等。
- `ix_t_shard_replica_shard(shard, priority)`：按 shard 取可读副本。
- `ix_t_shard_replica_kind_root(kind, root)`：按存储类型/根查询。

当前实现：`global`/`node` 按文件读取；`object` 的 POSIX 映射路径按文件读取，URI 形式返回 NEED_STAGE，由下游映射/取回；`offline` 副本类型已移除，磁带/离线位置由 exastore 管理。

### 3.7 `t_fs_mount`（已废弃）

旧版挂载记录表。新代码不写入；挂载状态以本机 OS 挂载表为准。

| 字段 | 类型 | 约束/默认 | 含义 |
|------|------|-----------|------|
| `id` | `BIGSERIAL` | 主键 | 记录主键 |
| `mount_point` | `TEXT` | `NOT NULL`、`UNIQUE` | 挂载点 |
| `type` | `TEXT` | `NOT NULL`，取值 `dataset/arcset` | 挂载对象类型 |
| `dataset_uid` | `UUID` | 可空 | dataset 挂载时的 UID |
| `arcset` | `BIGINT` | 可空，外键 `t_arcset(id)`，级联删除 | arcset 挂载时的 ID |
| `create_time` | `TIMESTAMPTZ` | `NOT NULL DEFAULT now()` | 记录创建时间 |

检查约束：dataset 类型必须有 `dataset_uid` 且 `arcset` 为空；arcset 类型反之。

## 4. JSON 字段常用键

JSON 字段不是外键，键由业务代码写入。当前常用键如下。

### `t_arcset.metadata`

| 键 | 含义 |
|----|------|
| `ec` | EC 参数，格式 `k+m`，如 `8+4` |
| `group_count` | 分区组数量 |
| `layout` | `raid3` / `raid5` |
| `partition_width` | partition 目录数字位数 |
| `seq_width` | shard 文件名 seq 位数 |
| `partition_capacity` | 单 partition 规划容量（字节） |
| `shard_max_bytes` | 创建时必填的 shard 大小上界；所有关联 dataset 必须一致 |
| `stripes_per_group` | `floor(partition_capacity / shard_max_bytes)`，创建时写入，placement 只读 |
| `data_capacity` | 可用数据容量（规划值） |
| `raw_capacity` | 原始容量（规划值） |
| `create_time` | 创建时间（RFC3339） |
| `format` | append 时从 dataset 继承的 shard 格式 |
| `compress` | append 时从 dataset 继承的压缩方式 |

### `t_shard.metadata`

| 键 | 含义 |
|----|------|
| `padded_size` | EC 条带补齐后的 shard 大小 |
| `original_size` | shard 原始大小 |
| `data_bytes` | DATA 实际数据字节数 |

`t_dataset_ref.metadata` 是 dataset SQLite 元数据的快照，常用键见 [`../sqlite/README.md`](../sqlite/README.md)。dataset SQLite 中的应用自定义表不会被 packfs 删除或复制到 PG；可检索摘要由应用写入 `t_dataset.metadata`（建议 `extensions.custom_indexes`），并随 metadata 快照同步到 `t_dataset_ref.metadata`。

## 5. 相关文档

- 两层存储与跨库顺序：[`../../docs/design/storage-architecture.md`](../../docs/design/storage-architecture.md)
- shard 定位与副本模型：[`../../docs/design/shard-location.md`](../../docs/design/shard-location.md)
- arcset 生命周期：[`../../docs/design/arcset-lifecycle.md`](../../docs/design/arcset-lifecycle.md)
- 命令语义：[`../../docs/design/commands-db.md`](../../docs/design/commands-db.md)
