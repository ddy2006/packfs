# packfs shard 目录、位置模型与表结构（讨论稿）

> 状态：部分实现（核心）；旧命令已移除，`examples/astro` 已迁移并验收，WebUI 已切换到元数据面 API。固定目录 create/发现已实现；2026-12 已收敛 `t_shard_replica` 生命周期（构建期 SQLite 副本定稿清理、定稿后规范路径、arcset complete 清空 PG 副本）并支持 dataset/arcset 对象存储规范根（全局文件优先）；全量 unpack 已接解析路径；`node_root` 仍待补。
> 范围：目录规范、shard 逻辑模型、物理副本、定位规则、packfs-cli 结果元数据。
> 不在本文展开：GC、容量口径、EC 调度细节。
>
> 文档地位：本文是固定目录、副本、定位、交接与增量构建的目标模型。相关文档已按本文回写；如仍有冲突，以本文为准。
>
> 权威边界：两层 DB 总览与 schema 清单见 [storage-architecture.md](storage-architecture.md)，DDL 以 `build/sqlite/dataset_schema.sql`、`build/postgres/arcset_schema.sql`（v1 baseline）和 `internal/db/postgres_migrations/` 为准；下游命名契约见 [downstream-handoff.md](downstream-handoff.md)，本文只定义规范路径与 partition。

## 1. 固定目录

```text
$STORE_ROOT/
├── datasets/<dataset_key>/
│   ├── dataset.db
│   ├── shard/                  # 可选；只有 DATA
│   ├── logs/
│   └── tmp/
└── arcsets/<arcset_key>/
    ├── <partition>/            # 00/01/...；DATA/EC/PAD 或为空
    ├── arcset.json             # arcset export 产物
    ├── logs/
    └── tmp/
```

- dataset 元数据在 `$STORE_ROOT/datasets/<dataset_key>/dataset.db`；arcset 元数据在 PostgreSQL。`$STORE_ROOT/arcsets/<arcset_key>/` 只保存 shard 文件、导出清单、日志和临时文件；shard 实际数据可以在全局目录、计算节点、对象存储、离线介质。
- `--dataset-db` 未指定且未设置 `PACKFS_STORE_ROOT`/`--store-root` 时，dataset 作用域命令默认使用当前目录的 `./dataset.db`；`dataset create` 在 store root 下使用固定目录。
- `arcset.json` 是 `arcset export` 生成的清单，不是权威元数据，也不参与定位。
- 运行状态只存在 `dataset.db` 或 PG，不设本地 `state/` 目录。
- packfs 只定义到 partition；对象存储池名、离线介质编号只作为物理位置元数据。
- 副本类型保留 `global`/`node`/`object`，移除 `offline`；`object` 与 `global` 使用相同的 `root + rel_path` 位置模型，可通过 POSIX 映射/网关或 staging 文件访问；磁带/离线位置由下游（exastore）管理。
- 规范 shard 数据位置（dataset 的 `shard/` 和 arcset 的 `<partition>/`）可以使用全局文件系统或对象存储后端：dataset metadata `shard_object_root`、arcset metadata `object_root` 记录对象存储规范根；同一 shard 同时存在两种规范副本时全局文件优先。`dataset.db`、`arcset.json`、日志和临时目录仍在全局文件系统。
- 不再有 `def/`；分组计划直接写入 `t_shard` + `t_segment`。
- 不再有 `arcsets/<arcset_key>/datasets/`，也不再有 `media/`。
- `dataset_key` 默认 `ds<uid 前 8 位>`；`arcset_key` 固定为 `arcset_<id>`，不使用可变的 arcset 名称。
- `dataset create` / `arcset create` 已支持固定目录默认路径；`dataset list`、WebUI、`fs mount --source-root` 已识别 `<dataset_key>/dataset.db`。显式 `--dataset-db` / `--shard-root` / `--target-root` 优先；`node_root` 仍待补。
- `dataset.db` 只由控制面写：`dataset create`、`dataset import-shard`、`dataset mark-built` 等命令；串行脚本直接调用，分布式流水线由 router 调用。构建节点只读，不直接写库。

## 2. 规范路径与 partition

### 2.1 规范路径

每个 shard 有一个规范相对路径；前缀由 dataset/arcset 目录上下文提供。

- dataset shard：`<shard_name>`，相对 dataset 的 `shard/` 目录。
- arcset shard：`<partition>/<logical_name>`，相对 arcset 目录。

对应前缀：

- dataset shard 目录：`$STORE_ROOT/datasets/<dataset_key>/shard/`
- arcset 目录：`$STORE_ROOT/arcsets/<arcset_key>/`

`logical_name` 规则：

- DATA：`<seq>D-<dataset_key>-<original_name>`
- EC：`<seq>E.<ext>`
- PAD：`<seq>P.<ext>`（0 字节）

> 命名中的 `<seq>` 指 arcset 的 `stripe_seq`；dataset 本地序号是 `t_shard.seq`。为避免重载，本文在 TSV 和说明中使用 `dataset_seq` / `stripe_seq`；当前 PG 列 `t_shard.seq` 表示 `dataset_seq`。

`logical_path` 是 shard 的规范相对路径，不应为空。
`t_shard_replica.rel_path` 可以为空；为空表示物理文件路径与 `logical_path` 相同（同名副本），非空表示物理路径与逻辑路径不同。

### 2.2 partition 定义

`partition` 是 arcset 内的物理分区编号，dataset 层没有 partition。

布局参数来自 arcset metadata（定义见 [arcset-lifecycle.md](arcset-lifecycle.md) §1）：`ec` / `layout` / `group_count` / `partition_capacity` / `shard_max_bytes` / `stripes_per_group` / `partition_width` / `seq_width`。`stripes_per_group` 决定每个 group 的条带数；逻辑数据容量 = `k × group_count × stripes_per_group × shard_max_bytes`；物理规划容量 = `(k+m) × group_count × partition_capacity`。

```text
partition = group_no × (k + m) + pos                      # raid3，默认
partition = group_no × (k + m) + ((pos + seq) % (k + m))  # raid5
```

- `group_count`：分区组数，创建时指定，默认 1；由 `arcset expand` 增加。
- `partition_capacity`：单个 partition 的容量，创建时必填。
- `shard_max_bytes`：创建时必填；`stripes_per_group = floor(partition_capacity / shard_max_bytes)`。
- `layout`：`raid3`（默认）或 `raid5`；`m=0` 时只接受 `raid3`。
- `group_no`：分区组序号，0-based。
- `pos`：条带内位置，`0..k-1` 为 DATA，`k..k+m-1` 为 EC。
- `seq`：组内条带序号，0-based，对应文件名中的 `<seq>`。
- `seq_width`：文件名中 `seq` 的零填充位数，默认 3，允许 1..5；`seq ≥ 10^seq_width` 报错。
- `partition_count = group_count × (k+m)`，范围 `0..partition_count-1`。
- `partition_width` 决定目录零填充位数，默认 2，最大 3；`partition_count ≤ 10^partition_width - 1`。
- 同一 stripe 在一个 partition 内最多一个 shard：`UNIQUE(arcset, partition, stripe_seq)`。
- `used_capacity` 按 partition 聚合 `t_shard.file_size`；PAD 为 0 字节。
- `m=0` 时没有 EC/PAD，`partition_count = group_count × k`，只接受 `raid3`。

## 3. shard 逻辑模型与物理副本

一个 shard 由两部分组成：

1. **逻辑 shard**：类型、规范相对路径、大小/校验、放置属性。
2. **物理副本**：一个或多个 `t_shard_replica`，每个副本有自己的根和相对路径。

### 3.1 arcset DATA shard

arcset 也有 DATA shard。构建期它的物理位置可能仍指向 dataset 的 shard 路径；经过跨节点传输或复制后，才会产生指向 arcset 规范路径的副本。

- 逻辑路径：`<partition>/<logical_name>`。
- 构建期 location：`kind=global/node`，`root` 指向 dataset 的 `shard/` 根，`rel_path=<shard_name>`。
- 复制后 location：增加或替换为 `root` 指向 arcset 目录，`rel_path=<partition>/<logical_name>`。
- `logical_path` 始终为 `<partition>/<logical_name>`；物理副本可以指向 dataset 根或 arcset 根。

### 3.2 `t_shard`：逻辑信息

PostgreSQL：

```sql
CREATE TABLE t_stripe (
  id BIGSERIAL PRIMARY KEY,
  arcset BIGINT NOT NULL REFERENCES t_arcset(id) ON DELETE CASCADE,
  group_no INTEGER NOT NULL,
  stripe_seq INTEGER NOT NULL,
  padded_size BIGINT NOT NULL DEFAULT 0,
  ec_state TEXT NOT NULL DEFAULT 'none'
    CHECK (ec_state IN ('none','pending','ready','stale')),
  UNIQUE (arcset, group_no, stripe_seq)
);

CREATE TABLE t_shard (
  id BIGSERIAL PRIMARY KEY,
  stripe BIGINT NOT NULL REFERENCES t_stripe(id) ON DELETE CASCADE,
  dataset_ref BIGINT REFERENCES t_dataset_ref(id) ON DELETE CASCADE,
  dataset_key TEXT,
  seq INTEGER,                 -- DATA 的 dataset 内序号；EC/PAD 为空
  type TEXT NOT NULL CHECK (type IN ('DATA','EC','PAD')),
  logical_path TEXT NOT NULL,  -- 规范相对路径
  file_size BIGINT NOT NULL DEFAULT 0,
  checksum TEXT,
  metadata JSONB NOT NULL DEFAULT '{}',
  partition INTEGER NOT NULL,
  pos INTEGER NOT NULL CHECK (pos >= 0),
  last_check TIMESTAMPTZ,
  CHECK (
    (type = 'DATA' AND dataset_ref IS NOT NULL
       AND dataset_key IS NOT NULL AND seq IS NOT NULL) OR
    (type IN ('EC','PAD') AND dataset_ref IS NULL
       AND dataset_key IS NULL AND seq IS NULL)
  )
);

CREATE UNIQUE INDEX ux_t_shard_stripe_pos
  ON t_shard(stripe, pos);
CREATE UNIQUE INDEX ux_t_shard_stripe_logical
  ON t_shard(stripe, logical_path);
CREATE UNIQUE INDEX ux_t_shard_data_seq
  ON t_shard(dataset_ref, seq) WHERE type = 'DATA';
```

PG 的 `t_shard` 在 placement/EC 确定时创建，不需要 `planned` 状态；构建计划的状态只用于 dataset SQLite。`t_shard` 不再直接引用 `t_arcset`，归属由 `t_stripe` 表达；对象模型见 [objects.md](objects.md)。

SQLite（dataset.db）：

```sql
CREATE TABLE t_shard (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  dataset INTEGER NOT NULL REFERENCES t_dataset(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  type TEXT NOT NULL CHECK (type = 'DATA'),
  logical_path TEXT NOT NULL,  -- 规范相对路径，通常为 <shard_name>
  state TEXT NOT NULL DEFAULT 'planned'
    CHECK (state IN ('planned','packed')),
  file_size INTEGER,
  checksum TEXT,
  metadata JSON,
  last_check DATETIME,
  UNIQUE (dataset, seq)
);

CREATE UNIQUE INDEX ux_t_shard_logical
  ON t_shard(dataset, logical_path);
```

SQLite 的 `JSON`/`DATETIME` 只是类型亲和，不强制 JSON/时间格式；与现有 schema 一致。

说明：

- PG 唯一约束：`t_stripe(arcset, group_no, stripe_seq)`、`t_shard(stripe, pos)`、`t_shard(stripe, logical_path)`、`t_shard(dataset_ref, seq) WHERE type='DATA'`；SQLite 保留 `seq NOT NULL` 和 `UNIQUE(dataset, seq)`。
- 去掉 `original_name`；原文件名包含在 `logical_path` 中（DATA）或由 `t_shard_replica.rel_path` 覆盖。
- `logical_path` 不允许为空；它是 shard 的规范相对路径。
- `t_shard_replica.rel_path` 可以为空；为空表示物理文件名与 `logical_path` 相同；非空表示物理路径不同（例如 arcset DATA 仍在 dataset 根下，`rel_path=<shard_name>`）。
- 实际读取使用 `root + (rel_path 或 logical_path)`。

### 3.3 `t_shard_replica`：物理副本

```sql
CREATE TABLE t_shard_replica (
  id BIGSERIAL PRIMARY KEY,
  shard BIGINT NOT NULL REFERENCES t_shard(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('global','node','object')),
  node_ip TEXT,                  -- node 类型使用
  root TEXT NOT NULL DEFAULT '', -- global/node 目录或节点路径 / object 存储根（路径或 URI）
  rel_path TEXT NOT NULL DEFAULT '', -- 空=与 logical_path 相同；非空=相对根的物理路径 / 对象 key
  state TEXT NOT NULL DEFAULT 'online'
    CHECK (state IN ('online','offline','staging')),
  priority INTEGER NOT NULL DEFAULT 0,  -- 数值小优先
  metadata JSONB NOT NULL DEFAULT '{}',
  last_check TIMESTAMPTZ,
  CHECK (kind <> 'node' OR node_ip IS NOT NULL)
);

CREATE UNIQUE INDEX ux_t_shard_replica_key
  ON t_shard_replica(shard, kind, COALESCE(node_ip, ''), root, rel_path);
CREATE INDEX ix_t_shard_replica_shard
  ON t_shard_replica(shard, priority);
CREATE INDEX ix_t_shard_replica_kind_root
  ON t_shard_replica(kind, root);
```

SQLite：字段相同，`id INTEGER PRIMARY KEY AUTOINCREMENT`，`shard INTEGER NOT NULL REFERENCES t_shard(id)`，`metadata JSON`、`last_check DATETIME`。

各类型语义：

| kind | node_ip | root | rel_path |
|------|---------|------|----------|
| `global` | 空 | 全局目录；为空表示默认根 | 物理相对路径 |
| `node` | 节点 IP | 节点绝对路径 | 物理相对路径 |
| `object` | 空 | 对象存储规范根（POSIX 映射路径或 URI） | 对象 key / 相对路径 |

多副本就是多条 `t_shard_replica`。读取按 `priority`（数值小优先）；`state=offline` 不直接读，由流水线 staging 后再读。`state=staging` 的进入/退出规则待定（见 §7），确定前不作为可读副本。

`dataset.db` 的 `t_shard_replica` 只用于构建阶段，`dataset mark-built` 时清空；冻结后的旧残留记录忽略。PG 的 `t_shard_replica` 只记录 arcset 构建/使用阶段的临时或额外副本位置，`arcset complete` 时清空；最终定稿的 dataset/arcset 不依赖副本表，按规范路径解析。`object` 的 `root` 为 POSIX 映射路径时按普通文件读取；为 URI 时当前 packfs 返回 NEED_STAGE，由下游映射/取回到文件或 staging 后读取。

### 3.4 为什么用副本表而不是数组

- 一个 shard 的副本数量不固定，1:N 关系用表更自然。
- 每个副本需要独立 `state` / `priority` / `last_check`；数组/JSON 列难以查询和更新。
- 可以按 `kind` / `root` 建索引，便于找某节点、某对象池、某介质的 shard。
- 若坚持单表数组，只能用 `TEXT`/JSON 存多行，代价是唯一约束、按位置查询、并发更新都变弱，不建议。

### 3.5 构建流程：t_file + t_segment + t_shard 即完整计划

`t_file`、`t_segment`、`t_shard` 三张表已经包含 shard 打包的全部信息，不需要额外的 plan 表、plan 文件或 plan 接口。

- `t_file`：源文件路径、大小、checksum。
- `t_segment`：一个 shard 包含哪些文件/片段、源偏移、大小、顺序。
- `t_shard`：shard 序号、逻辑路径、类型、状态、打包后大小/checksum。

构建流程：

1. `dataset create --dataset-db=./dataset.db --root-dir=...` 扫描目录，写 `t_file`；同时写 `t_shard(state=planned)` 和 `t_segment`；不打包。
2. `shard pack --dataset-db=... --dataset-seq=N` 读取 `t_shard` + `t_segment`，生成 shard 文件，输出 `shards.tsv` + `replicas.tsv`；不写数据库。
3. `dataset import-shard --dataset-db=... --metadata-dir=...` 读取 TSV，更新 `t_shard.file_size/checksum/state=packed`，插入构建期 `t_shard_replica`（`building` 阶段）；只写 dataset SQLite，不写 PG。
4. `dataset mark-built --dataset-db=...` 检查所有 DATA shard 已 packed、checksum 通过，清空 SQLite 构建期副本记录，置 dataset `built` 并冻结 SQLite。

数据操作与元数据操作分开：

- 数据操作：`shard pack`、`stripe pad`、`stripe ec`、`stripe recover`、`shard copy` 等，只读元数据、写 shard 文件，不写库。
- 元数据操作：`dataset create`、`dataset import-shard`、`dataset mark-built`、`arcset append`、`arcset import-data-shard`、`arcset import-recovered`、`arcset import-parity` 等，写 dataset SQLite 或 PG。
- 串行环境由脚本直接调用这些命令；分布式环境由数据面 worker 执行 shard 命令，router 执行元数据命令，构建节点不写库。

示例：3 个文件、2 个 shard。

```text
t_file:    (1, ds/000.dat, 10240), (2, ds/001.dat, 10240), (3, ds/002.dat, 10240)
t_shard:   (seq=0, logical_path=0000.tar, state=planned)
           (seq=1, logical_path=0001.tar, state=planned)
t_segment: (shard=0, file=1, file_offset=0, size=10240)
           (shard=0, file=2, file_offset=0, size=10240)
           (shard=1, file=3, file_offset=0, size=10240)
```

自定义分组（如 astro 的 channel/time）只影响“谁决定 `t_shard`/`t_segment` 的分组”，不影响模型：

- `dataset create` 增加分组参数；或
- 一次性导入分组结果，写入 `t_shard` + `t_segment`。

导入内容不是持久 plan，只是输入；最终仍落在三张表。

### 3.6 dataset shard 与 arcset DATA shard 的交接

dataset shard 和 arcset DATA shard 不是两个独立对象，而是同一份 shard 的两个阶段：

- dataset SQLite 的 `t_shard` / `t_shard_replica`：打包计划和构建期结果；构建阶段以 SQLite 副本记录优先，`dataset mark-built` 清理后只用规范路径。
- PG 的 `t_shard` / `t_shard_replica`：进入 arcset 后的放置和临时/额外副本；`arcset complete` 后只保留 `t_shard` placement，不依赖副本记录。

交接规则：

- 交接标记是 PG 中存在对应 DATA shard 行；不需要额外状态字段。
- 交接前：dataset SQLite 副本是权威，用于 `shard pack` 之后、`arcset import-data-shard` 之前。
- 交接后：位置由 PG placement 关系 + 规范路径表达；临时/额外副本可以写入 PG `t_shard_replica`，但不自动创建默认规范路径副本。
- dataset mark-built 清空 SQLite 副本；旧冻结文件残留记录读取时忽略。
- PG `t_dataset_shard_summary` 仅是 dataset 级 shard 检索摘要（`planned/packed`），不是 placement；未加入 arcset 的 dataset 也有摘要，DATA 加入 arcset 后与 `t_shard` 通过 `(dataset_ref, seq)` 逻辑关联，EC/PAD 不进入摘要表。
- dataset 独立挂载时，SQLite 副本不可用且 dataset 已注册 arcset，可按 PG 关系回退 arcset 规范路径或 PG 临时副本位置；不保证 dataset 根下始终保留副本。
- 一个 dataset 最多注册到一个 arcset（`r_arcset_dataset_ref` 对 `dataset_ref` 唯一），因此按 `dataset_uid + seq` 回退 PG 是确定的。

## 4. 定位规则

### 4.1 dataset 级

入口有两种：

- 缺省：未指定 `--dataset-db` 时使用当前目录的 `./dataset.db`；shard 相对路径为 `./shard/<shard_name>`。
- 按目录指定：`--dataset-db=<dir>/dataset.db`（或 dataset 目录）。直接以该目录的 `dataset.db` 为准，shard 相对路径为 `<dir>/shard/<shard_name>`。
- 按 dataset 名/全局目录：`$STORE_ROOT/datasets/<dataset_key>/dataset.db`，其后规则相同。

三种入口使用相同的 dataset 模式解析规则：

1. dataset 处于 `building` 时，SQLite `t_shard_replica` 中可用的 `global`/`node`/`object` 记录优先，按 `priority`/`state` 解析；`dataset mark-built` 后忽略残留记录。
2. 无可用副本记录（或显式记录均不可用）时按规范路径回退，同一 shard 全局文件优先于对象存储：
   1. 全局文件：`<shard_root>/<logical_path>`；未设置 `shard_root` 时为 `<dataset.db 所在目录>/shard/<logical_path>`。
   2. 若 dataset 已加入 arcset，再查 `<arcset_root>/<partition>/<logical_name>`。
   3. 对象存储：dataset metadata `shard_object_root` + `<logical_path>`；如果已加入 arcset 且 arcset metadata 有 `object_root`，再查 arcset 对象根 + `<partition>/<logical_name>`。
   4. 仍不可用返回 `NEED_STAGE`。
3. 若 dataset 配置 PG 且已注册 arcset，可读取 PG `t_shard_replica` 中该 DATA shard 的临时/额外副本记录（`global`/`node`/`object`），同样优先于规范路径回退。
4. PG 回退/解析只用于读取，不修改 dataset SQLite 的副本记录；`object` 的 POSIX 映射路径按普通文件读取，URI 形式返回 `NEED_STAGE`。
5. 未配置 PG 的独立 dataset 不读取 PG，只能使用 SQLite 构建期副本和 dataset 规范位置。

> `shard path` / `shard copy` / `shard verify` / `shard unpack` / `fs mount` / `fsck --dataset-db` 按同一规则解析；全量 `shard unpack` 也使用解析后的路径。

### 4.2 arcset 级

arcset 模式只以 PG 为准，不读取 dataset SQLite 的构建期副本记录。

1. 从 PG 取 `t_shard` 和 `t_shard_replica`（PG 副本记录只保存临时/额外副本位置）。
2. 按 `priority` 依次解析副本：
   - `global`：`<root or default_root/current_path>/<rel_path 或 logical_path>`
   - `node`：当前节点 == `node_ip` 时用 `<root>/<rel_path 或 logical_path>`；否则 NEED_STAGE
   - `object`：`root` 为 POSIX 映射路径时按文件读取；为 URI 时返回 NEED_STAGE，由下游映射/取回到文件后读取。
3. 无可用副本记录或显式记录都不可用时，按规范路径回退：
   1. 全局文件：`<arcset default_root/current_path>/<partition>/<logical_name>`；DATA shard 再按 PG 关系回退到 dataset 规范 shard 路径。
   2. 对象存储：`<arcset object_root>/<partition>/<logical_name>`；DATA shard 再按 PG 关系回退到 dataset 的 `shard_object_root` + dataset 逻辑路径。
   3. 仍不可用返回 `NEED_STAGE`。
4. 校验 size / checksum；失败时尝试下一副本，全部失败则报错。

默认根：

- dataset 使用 metadata `shard_root`（未设置时为 `<dataset_dir>/shard/`）和可选 `shard_object_root`。
- arcset 使用 metadata `default_root`（若已写入），否则回退 `current_path`；可选 `object_root`。`node_root` 尚未写入。
- `global` 的 `root` 为空时：DATA 仍属于 dataset 时用 dataset 的 `shard_root`；EC/PAD 或已复制到 arcset 目录的 shard 用 arcset 的 `default_root`/`current_path`。
- `object` 的 `root` 为空时使用对应对象规范根；无对象规范根且非 POSIX 映射时返回 NEED_STAGE。
- `node` 的 `root` 为空时：当前同样回退上述根；`node_root` 写入后切换为节点默认根。

### 4.3 约定

- `dataset mark-built` 清空 SQLite 构建期副本并冻结；`arcset complete` 清空该 arcset 的 PG 副本；旧 `offline` 副本记录忽略并在清理时移除。
- 解析阶段只读，不修改数据库；不可用副本记录会继续回退规范路径。
- 本地文件存在但校验失败时报错，并尝试其他副本。
- `NEED_STAGE` 输出 shard 列表（节点/对象池、rel_path 或 logical_path），供流水线取数。
- `stripe ec`、`stripe recover`、`stripe validate` 和 `shard unpack` 要求所需 shard 至少有一个可访问副本；否则 fail-fast。`fs mount` 只需元数据可读，缺失 shard 在 `open` 时返回错误。
- 构建期副本由 `dataset import-shard` 写入 dataset SQLite；交接后的临时/额外副本由 router 调 `arcset add-replica`/`remove-replica` 更新 PG；`arcset complete` 会清理全部 PG 副本。只读命令不改库。
- `shard path` 在无可用显式副本且规范路径也不可用时输出合成的 `NEED_STAGE` 条目；可用时输出合成的规范路径条目（全局文件为 `kind=global`，对象存储为 `kind=object`），保持调用方兼容。

## 5. packfs-cli 结果元数据

CLI 现有 JSON 输出可供人工查看；控制面入库建议使用 `--metadata-out=<dir>` 输出：

- `shards.tsv`：一行一个 shard；
- `replicas.tsv`：一行一个物理副本。

实际入库由控制面执行；`shard pack`/`stripe ec`/`stripe pad` 不直接写库。单机模式由脚本调用数据命令后执行 `dataset import-shard` 或 `arcset import-parity`；分布式模式由 router 调用元数据命令。

### 5.1 DATA shard（`shard pack`）

`shards.tsv` 字段：

`dataset_uid`、`dataset_key`（当前可为空）、`dataset_seq`、`type=DATA`、`logical_path`、`file_size`、`checksum`、`segments`

`replicas.tsv` 字段：

`dataset_uid`、`dataset_seq`、`kind`、`node_ip`、`root`、`rel_path`、`state`、`priority`

默认 location：

- dataset 的 `shard/` 下：`kind=global`，`root` 为实际输出根（`dataset mark-built` 会清空 SQLite 构建期副本记录；定稿后按 dataset `shard_root`/规范目录解析），`rel_path=<shard_name>`
- 节点本地：`kind=node`，`node_ip` 由路由模块提供，`root` 为节点绝对路径，`rel_path=<shard_name>`
- 对象存储：`kind=object`，`root` 为对象存储根（POSIX 映射路径或 URI），`rel_path` 为对象 key/相对路径；POSIX 映射路径可直接读取，URI 当前返回 NEED_STAGE 由下游映射/取回
- 离线介质不再使用 packfs 副本类型；磁带/离线位置由下游（exastore）管理

### 5.2 EC/PAD shard（`stripe ec` / `stripe pad`）

`shards.tsv` 字段：

`arcset_id`、`group_no`、`stripe_seq`、`partition`、`pos`、`type=EC|PAD`、`logical_path`、`file_size`、`checksum`、`padded_size`、`original_size`

`replicas.tsv` 字段：

`arcset_id`、`partition`、`stripe_seq`、`pos`、`kind`、`node_ip`、`root`、`rel_path`、`state`、`priority`

默认 location：

- arcset 目录：`kind=global`，`root` 为实际输出根（为空时按 arcset `default_root`/`current_path` 解析），`rel_path=<partition>/<logical_name>`；规范默认路径在 `arcset import-parity`/`arcset add-replica` 中不写入 PG 副本表。
- 节点本地：`kind=node`，`node_ip`，`root` 为节点绝对路径，`rel_path=<partition>/<logical_name>`
- 额外对象位置：`kind=object`，`root` 为对象存储根（POSIX 映射路径或 URI），`rel_path=<partition>/<logical_name>` 或对象 key；URI 当前返回 NEED_STAGE。

### 5.3 DATA 进入 arcset（`arcset import-data-shard`）

返回每个 DATA shard 的放置结果：

- `dataset_uid`、`dataset_seq`
- `partition`、`group_no`、`stripe_seq`、`pos`
- `logical_path`
- 只写 PG placement 关系，不自动写 `t_shard_replica`；定稿后的 DATA shard 通过 arcset 规范路径或 dataset 规范路径回退解析。

跨节点传输或复制后，由路由模块按需登记 `node`/额外 `object`/非默认 `global` 副本；`arcset complete` 清空这些临时/额外副本记录。

## 6. 未闭环问题

1. **对象存储/离线介质（已定）**：副本类型保留 `global`/`node`/`object`，移除 `offline`；`object` 的 POSIX 映射路径可按文件读取，URI 形式返回 NEED_STAGE，由下游映射/取回后按文件接口读取；离线/磁带位置由 exastore 管理。
2. **`rel_path` 为空时的语义（已定）**：`t_shard_replica.rel_path` 为空表示与 `logical_path` 相同；非空表示物理路径不同。所有副本遵循该规则。
3. **默认根字段**：dataset metadata 使用 `shard_root`/`shard_object_root`，arcset metadata 使用 `default_root`/`object_root`/`current_path`；`node_root` 尚未写入；对象 URI 由下游映射或 staging 后按文件路径访问。
4. **副本校验与回退**：是否每副本单独存 `checksum`/`verified_at`；校验失败时是否自动尝试下一副本。
5. **副本迁移原子性**：先加新 location、校验通过、再删旧 location；`priority`/`state` 如何配合。
6. **`shard pack` 输出接口（已定）**：`shard pack --dataset-db --dataset-seq` 读 `t_shard`/`t_segment`，只输出 `shards.tsv` + `replicas.tsv`，不写库；`dataset import-shard` 入库。剩余问题是 TSV 字段版本化。
7. **mount/unpack 数据未就位**：FUSE `open` 的错误码、staging 后缓存刷新。
8. **保留/删除**：arcset 引用期间 `dataset.db` 不能删；节点 IP/对象池/介质编号生命周期。
9. **GC 与容量**：`used_capacity` 按逻辑还是物理计算，暂缓。

## 7. 增量构建流程

目标：dataset 计划、dataset DATA shard 打包、arcset DATA 导入、EC/PAD 生成都由细粒度命令驱动。数据面命令只写 shard 文件，元数据面命令写 SQLite/PG。

### 7.1 流程

1. **创建 dataset 计划**

   ```sh
   packfs dataset create --dataset-db=./dataset.db --root-dir=... --shard-max-bytes=...
   ```

   写 `t_file` + `t_shard(planned)` + `t_segment`；`status=building`；不打包。

2. **加入 arcset**

   ```sh
   packfs arcset append --id=1 --dataset-db=./dataset.db
   ```

   注册 `t_dataset_ref` / `r_arcset_dataset_ref`、`dataset_key`、`append_order`；不构建 shard、不冻结 SQLite；`building` 状态允许 append。

3. **异步构建 dataset DATA shard**

   ```sh
   packfs dataset list-shards --dataset-db=./dataset.db --state=planned
   packfs shard pack --dataset-db=./dataset.db --dataset-seq=N --metadata-out=...
   packfs dataset import-shard --dataset-db=./dataset.db --metadata-dir=...
   ```

   全部 shard packed 后：

   ```sh
   packfs dataset mark-built --dataset-db=./dataset.db
   ```

   置 `status=built` 并冻结 SQLite。

4. **增量导入 arcset DATA**

   ```sh
   packfs arcset import-data-shard --id=1 --dataset-uid=... --dataset-seq=N
   ```

   每次只登记一个 packed shard；只写 PG placement，不自动写默认副本记录，不移动文件。位置由 `global_order = 前面 dataset 的 shard_count + dataset_seq` 计算，调用方可以乱序循环。若目标槽位已有 PAD，替换 PAD 行并删除该 stripe 的 EC 行，置 `ec_state=stale`。

5. **EC 与 PAD**

   所有 DATA 导入后，对满 stripe：

   ```sh
   packfs stripe ec --arcset-id=1 --group=G --stripe-seq=S --metadata-out=...
   packfs arcset import-parity --id=1 --metadata-dir=...
   ```

   最后一个不满 stripe：

   ```sh
   packfs stripe pad --arcset-id=1 --group=G --stripe-seq=S --metadata-out=...
   packfs arcset import-parity --id=1 --metadata-dir=...
   ```

   DATA 不在本节点时先用 `shard path` 查看副本，必要时 `shard copy` staging；不可访问则 `NEED_STAGE`。

6. **收尾**

   ```sh
   packfs stripe validate --arcset-id=1 --group=0 --stripe-seq=N
   # 失败时先收集有效 DATA/EC，再按 stripe 恢复坏 DATA
   packfs stripe recover --arcset-id=1 --group=0 --stripe-seq=N --metadata-out=...
   packfs arcset import-recovered --id=1 --metadata-dir=...
   packfs arcset complete --id=1
   packfs arcset export --id=1
   ```

7. **追加 dataset**

   重复步骤 1–6；旧 PAD 可能被填充，受影响的 stripe 删除 EC 行并重算。

### 7.2 命令面

- 数据面：`shard pack`、`shard unpack`、`stripe list`、`stripe show`、`stripe pad`、`stripe ec`、`stripe recover`、`stripe validate`、`shard copy`、`shard verify`、`shard path`。
- 控制面：`dataset create`、`dataset import-shard`、`dataset mark-built`、`arcset append`、`arcset import-data-shard`、`arcset import-recovered`、`arcset import-parity`、`arcset complete`、`arcset export`。
- 数据面命令不写 SQLite/PG；元数据面命令不搬运 shard 文件。

### 7.3 待确认

- EC staging 是写 `t_shard_replica(state=staging)`，还是只用 `tmp/` 临时文件。
- `stripe recover` 只输出 DATA，用 `import-recovered` 导入；EC 修复用 `stripe ec`，输出用 `import-parity` 导入。
- `stripe validate` 是否拆成 `shard verify` + `arcset update-health`。
- `t_dataset_ref.sqlite_path` 是否保留绝对路径，还是由 `$STORE_ROOT` + key 推导。
- 数据面命令是否额外支持 `--task-file`，供无 DB 权限的数据节点使用。
