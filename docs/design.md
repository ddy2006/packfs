# packfs 设计文档

> 2026-10-23：缺口与后续功能的概要设计（讨论中）见 [docs/design/](design/README.md)，术语见 [docs/design/glossary.md](design/glossary.md)。数据库分两层：dataset SQLite + 全局 PostgreSQL，见 [design/storage-architecture.md](design/storage-architecture.md)。磁带相关职责归下游存储系统；arcset 状态模型以 [design/arcset-lifecycle.md](design/arcset-lifecycle.md) 为准（`defined` / `building` / `completed` + health）。
>
> 2026-12 起，固定目录、副本、定位与增量构建以 [design/shard-location.md](design/shard-location.md) 为准；命令与状态矩阵以 [design/commands-db.md](design/commands-db.md)、[design/arcset-lifecycle.md](design/arcset-lifecycle.md) 为准。

## 功能概述

- **打包**：将目录下所有文件打包成多个 shard。支持 bin（二进制拼接）、tar 和 iso，支持 zstd / xz 压缩（shard 级或 segment 级）。bin 支持大文件跨 shard；tar/iso 不拆分文件。`zstd_seekable` 未实现，入口直接报错。
- **解包**：从 shard 文件恢复原始文件，自动处理压缩。支持 bin、tar 和 iso。
- **挂载**：通过 FUSE 只读挂载已构建的 dataset，或挂载 arcset；arcset 挂载跨 PG 与 dataset SQLite 读取。bin/tar 支持挂载，iso 不纳入 FUSE 新功能。
- **校验**：重算 SHA-256 checksum 与 DB 记录对比；recover 不改变 checksum。
- **导出**：`arcset export` 生成 `arcset.json`，不复制 dataset SQLite。

## 领域模型

```
dataset SQLite ──dataset_uid──> PG t_dataset_ref ──r_arcset_dataset_ref──> t_arcset
       │                                                                       │
       ├── t_shard(DATA) ──> t_segment ──> t_file                              │
       └────────────────────────────── PG t_shard(DATA/EC/PAD) <───────────────┘
```

| 实体 | 存储 | 说明 |
|------|------|------|
| dataset | 每 dataset 一个 SQLite | 不可变文件集合，从磁盘目录递归扫描创建 |
| arcset | PostgreSQL | 多个 dataset 的聚合容器，shard 的父级 |
| shard（dataset 层） | dataset SQLite | 打包后的 DATA shard，含 SHA-256 checksum |
| shard（arcset 层） | PostgreSQL | DATA/EC/PAD 的布局与全局清单 |
| segment | dataset SQLite | shard 内一个片段，对应源文件的某个字节范围 |
| file | dataset SQLite | dataset 内的单个文件记录 |

## 数据库设计

两层存储，完整定义见 [design/storage-architecture.md](design/storage-architecture.md)。

| 层 | 存储 | 内容 |
|----|------|------|
| dataset | 每个 dataset 一个 SQLite，默认 `./dataset.db` | `t_dataset` / `t_file` / `t_segment` / `t_shard`（仅 DATA）/ `t_shard_replica` |
| arcset | 全局 PostgreSQL | `t_dataset_ref` / `t_arcset` / `r_arcset_dataset_ref` / `t_shard`（DATA/EC/PAD）/ `t_shard_replica` |
| 挂载 | 本机 OS 挂载表 | 不持久化；`t_fs_mount` 废弃 |

- 无跨库外键；逻辑键为 `dataset_uid` + `dataset_seq`。
- `dataset create` 只写计划；`shard pack` + `dataset import-shard` 异步构建；`dataset mark-built` 后冻结。
- `arcset append` 只注册 relation，不冻结 dataset SQLite。
- 不记录 relation 的 absorbed 状态；arcset `t_shard` 中 DATA 行表示 shard 已导入。
- 大部分业务字段存在 JSON `metadata` 列中，表结构只保留 id、关联键和核心状态。
- 完整 DDL：`build/sqlite/dataset_schema.sql`、`build/postgres/arcset_schema.sql`。

### dataset SQLite

| 表 | 说明 |
|----|------|
| `t_dataset` | `uid`、name、`status`（`building` / `built`）、metadata、current_path |
| `t_file` | 原始文件路径、大小、checksum、dataset |
| `t_shard` | `seq`、`logical_path`、`type=DATA`、`state`（planned/packing/packed/failed）、大小、sha256 |
| `t_shard_replica` | shard 的构建期副本：kind/node_ip/root/rel_path/state/priority |
| `t_segment` | shard 内 offset/size/csize，关联 file 与本地 shard |

dataset metadata：

| 属性 | 说明 |
|------|------|
| num_files | 文件总数量 |
| total_bytes | 数据集总数据量 |
| format | `bin` / `tar` / `iso`，缺省 `bin` |
| compress | `zstd` / `xz` / `segment:zstd` / `segment:xz`；缺省不压缩 |
| shard_max_bytes | shard 最大字节数，0=不限制 |
| shard_root | DATA shard 输出目录；未设置时用 `<dataset_dir>/shard/` |
| shard_count | shard 数量 |
| shard_sort_regex / shard_sort_index | dataset 内 shard 排序键；只影响逻辑顺序，arcset 位置由 `arcset import-shard` / `import-data` 计算 |

### PostgreSQL

| 表 | 说明 |
|----|------|
| `t_dataset_ref` | 全局 dataset 身份：`uid`、`sqlite_path`、name |
| `t_arcset` | arcset 参数、`status` / `build_phase` / `health` / `parity_degraded` |
| `r_arcset_dataset_ref` | arcset–dataset 关系、`dataset_key`、`append_order` |
| `t_shard` | DATA/EC/PAD 布局、`logical_path`、partition/stripe/pos |
| `t_shard_replica` | arcset 层活副本：kind/node_ip/root/rel_path/state/priority |

arcset metadata：

| 属性 | 说明 |
|------|------|
| create_time | 创建时间 |
| ec | `"8+4"`；无 EC 为 `"8+0"` |
| group_count | 分区组数 |
| layout | `raid3` / `raid5` |
| partition_width / seq_width | 目录/序号位数 |
| partition_capacity | 单分区容量 |
| data_capacity / raw_capacity | 规划容量 |
| shard_max_bytes | 首次 append 从 dataset 继承 |
| total_bytes / shard_count / sum_bytes / net_bytes | 统计 |

PG shard metadata：`padded_size`、`original_size`、`data_bytes`。

#### file / segment

file metadata：`file_mode`、`ctime`、`mtime`。segment 字段：`offset`、`size`、`csize`、`shard`、`file`、`file_offset`、`file_size`。

## 分组计划

不再使用 `.def` 文件。分组结果直接写入 `t_shard` + `t_segment`：

- `dataset create` 扫描源目录，写 `t_file` + `t_shard(state=planned)` + `t_segment`；默认使用当前目录的 `./dataset.db`。
- 自定义分组（如 astro 的 channel/time）通过 `dataset create` 分组参数，或一次性导入分组结果；导入内容不是持久 plan。
- `shard pack --dataset-seq=N` 读 `t_shard` + `t_segment`，生成一个 shard，输出 `shards.tsv` + `replicas.tsv`。
- `dataset import-shard` 写回 packed 状态和副本；`dataset mark-built` 冻结 SQLite。

```sh
packfs dataset create --root-dir=/data --dataset-db=./dataset.db \
  --shard-max-bytes=1073741824
packfs dataset list-shards --dataset-db=./dataset.db --state=planned
packfs shard pack --dataset-db=./dataset.db --dataset-seq=0 \
  --metadata-out=/work/meta/0
packfs dataset import-shard --dataset-db=./dataset.db --metadata-dir=/work/meta/0
packfs dataset mark-built --dataset-db=./dataset.db
```

dataset 与目标 arcset 的 `format` / `compress` / `shard_max_bytes` 不一致时，直接新建 dataset；首版不提供 `dataset rebuild`。

## 压缩

`compress` 参数控制压缩配置：

| 值 | 级别 | 算法 | 支持 mount |
|----|------|------|-----------|
| `""` | — | 无 | 是 |
| `"zstd"` | shard | zstd | 是，但每次读取全量解压 |
| `"xz"` | shard | xz | 是，但每次读取全量解压 |
| `"segment:zstd"` | segment | zstd | 是 |
| `"segment:xz"` | segment | xz | 是 |
| `"zstd_seekable"` | shard | zstd seekable | 否，未实现 |

## 状态机

```
dataset SQLite:  building ──shard pack/import──> built + frozen
                    ▲
                    └── arcset append 不冻结
arcset:          defined ──> building ──> completed
                                ▲             │
                                └── append ───┘
```

> 注：完整模型见 [design/arcset-lifecycle.md](design/arcset-lifecycle.md)：`status` + `build_phase` + `health` + `parity_degraded`；`completed` 仍可 append/expand，介质状态属于下游存储系统。

| 状态 | 实体 | 含义 |
|------|------|------|
| `building` | dataset SQLite | 计划已生成，DATA shard 尚未全部 packed |
| `built` | dataset SQLite | 所有 DATA shard 已 packed 并写入 checksum |
| frozen | dataset SQLite | `dataset mark-built` 后只读；append 不触发冻结 |
| `defined` / `building` / `completed` | arcset | 生命周期状态（`build_phase` 区分阶段） |
| `ok` / `degraded` / `failed` | arcset health | 数据健康/恢复状态，与 status 正交 |

## 纠删码（EC）

基于 Reed-Solomon，将 k 个 data shard 编码为 k+m 个 shard，允许丢失任意 ≤m 个。

**参数约束**：k 范围 1..24；m 为 0 或 `{2,4,6}`；arcset 工程约束 `k+m ≤ 24`。`m=0` 表示不启用 EC，只生成 k 个数据 shard，无 EC/PAD。

**大文件**：100GB 级 shard 必须使用 [design/ec-streaming.md](design/ec-streaming.md) 的分块流式编码/恢复/校验，禁止整 shard 读入内存。

**EC 文件命名**：`<partition>/<seq>D-<dataset_key>-<原名>`（数据）/ `<partition>/<seq>E.<ext>`（校验）/ `<partition>/<seq>P.<ext>`（填充）；partition 目录默认 2 位、最大 3 位，seq 默认 3 位、最大 5 位，0-based；见 [design/arcset-lifecycle.md](design/arcset-lifecycle.md)。

**流程**：
```
1. arcset create --target-root=DIR --ec=8+4   # 不启用 EC：--ec=8
2. dataset create（计划）；arcset append（注册，不冻结）
3. shard pack + dataset import-shard；全部 packed 后 dataset mark-built
4. arcset import-shard / import-data（写 PG placement，不移动文件）
5. shard ec + shard pad → arcset import-ec
6. arcset validate --stage=all
```

**恢复**：
```sh
packfs shard recover --arcset-id=1 --group=0 --stripe-seq=0
packfs arcset import-shard --id=1 --metadata-dir=...
```
定位 stripe/position → 收集存活 shard → 分块 ReconstructStripe → 流式 VerifyStripe。重建后的 SHA-256 必须与原记录一致，不更新 checksum；`m=0` 时任意数据 shard 丢失都无法恢复。

**修改 EC 参数**：首版不实现 `arcset rebuild`；需要新建 arcset 重新构建。

### dataset build 完成

1. `dataset create` 生成计划，`shard pack` + `dataset import-shard` 逐个写 packed 状态。
2. `dataset mark-built` 校验所有 DATA shard checksum，并确认数量与计划一致。
3. `t_dataset.status=built`，冻结 dataset SQLite；`arcset append` 不再冻结。

原 `dataset finalize` 取消：不再复制全局 `packfs.db`，dataset SQLite 本身即自包含元数据。

### shard_count 检查

`dataset create` 写入 `metadata["shard_count"]`，build / validate 执行比较：

| 实际 vs 预期 | 行为 |
|-------------|------|
| 相等 | OK；dataset build 置 `built`，arcset validate all 置 `completed` |
| 实际 > 预期 | warn + 更新 `shard_count`；同上 |
| 实际 < 预期 | 报错拦截 |
| 未设置 | 跳过检查 |

## WebUI 管理面板

`packfs-webui --addr=127.0.0.1:8080 --db-dir=/data/packfs/datasets` 启动独立 HTTP server，WebUI 编译进独立二进制。dataset 端点读独立 SQLite，arcset 端点使用 `PACKFS_PG_URL`；未配置 PG 时 dataset 功能仍可用。

### 架构

```
浏览器 ── HTTP ──> packfs-webui
                    ├─ /api/*  → REST handler (cmd/webui/handler/)
                    └─ /*      → 内嵌静态文件 (//go:embed all:frontend)
```

### REST API

```
GET    /api/health                           → 健康检查（含 PG 状态）
GET    /api/datasets                         → 扫描 dataset 目录
POST   /api/datasets                         → 创建 dataset 计划
GET    /api/datasets/{uid}                   → dataset 详情
GET    /api/datasets/{uid}/files|shards      → 文件 / shard 清单
POST   /api/datasets/{uid}/mark-built        → 校验并置 built
POST   /api/datasets/{uid}/import-shard      → 导入 packed 元数据

GET    /api/arcsets                          → 列表（PG）
POST   /api/arcsets                          → 创建
GET    /api/arcsets/{id}                     → 详情 + dataset relation
POST   /api/arcsets/{id}/append              → 注册 dataset（不冻结）
POST   /api/arcsets/{id}/import-data         → 登记 DATA placement（不移动）
POST   /api/arcsets/{id}/import-ec|validate|expand|export
GET    /api/arcsets/{id}/shards|plan         → shard 清单 / 条带布局

GET    /api/fs/mounts                        → 本机 OS 挂载表中的 packfs 挂载
POST   /api/fs/fsck                          → dataset / arcset 只读完整性检查
```

完整端点与缺口见 [design/api-webui.md](design/api-webui.md)。

### 前端

- 纯 HTML/CSS/JS，无框架
- 工作流管道：页面顶部横向展示 `📁 源目录 → 📦 Dataset → 🔧 Shard → 📚 Arcset → 🛡️ EC → 🤝 移交下游存储`
- EC 可视化：data shard 大方块 + EC parity 小方块，丢失/恢复状态颜色区分
- CLI 命令栏：实时显示对应 packfs 命令，可一键复制
- 文件系统页签：展示 `packfs-webui` 所在环境的 packfs 挂载和 fsck 结果，不提供挂载/卸载按钮；容器内只显示容器命名空间

### 与 CLI 的关系

WebUI 和 CLI 共用 `datasetops` / `arcsetops` / placement / EC / validate / export 逻辑。WebUI 只调用元数据面操作，`shard pack`/`shard ec`/`shard copy` 等数据面命令由流水线 worker 执行；界面只展示可复制的 CLI 命令。WebUI 已拆为独立二进制 `packfs-webui`；挂载/卸载仍由 CLI 触发。

## 幂等性

dataset SQLite 中 `dataset import-shard` 按 `(dataset, seq)` 幂等 upsert；`shard pack` 输出的 checksum 用于校验。PG 的 `t_shard` 按 `(arcset, logical_path)`、`(arcset, dataset_ref, seq)` 与 `(arcset, group_no, stripe_seq, pos)` 幂等；`arcset import-shard`/`import-data`/`import-ec` 可按 checksum 重试。
