# packfs 系统概览

> 本文是系统级概览，只保留总体视图；数据库、状态机、EC、命令、WebUI 的细节以专题文档为准。
> 关联：[storage-architecture.md](storage-architecture.md)、[shard-location.md](shard-location.md)、[arcset-lifecycle.md](arcset-lifecycle.md)、[ec-streaming.md](ec-streaming.md)、[commands-db.md](commands-db.md)、[packaging.md](packaging.md)、[api-webui.md](api-webui.md)。
> 数据面 I/O、性能、执行与基准见 [../data-plane/README.md](../data-plane/README.md)。

## 1. 功能概述

- **打包**：将目录下文件打包成多个 shard。支持 bin（二进制拼接）、tar 和 iso，支持 zstd / xz 压缩（shard 级或 segment 级）。bin 支持大文件跨 shard；tar/iso 不拆分文件。`zstd_seekable` 未实现，入口直接报错。
- **解包**：从 shard 恢复原始文件，自动处理压缩；支持 bin、tar 和 iso。
- **挂载**：通过 FUSE 只读挂载 dataset 或 arcset；arcset 挂载跨 PG 与 dataset SQLite 读取。bin/tar 支持挂载，iso 不纳入 FUSE 新功能。
- **校验**：重算 BLAKE3 checksum 与 DB 记录对比；recover 不改变 checksum。
- **导出**：`arcset complete` 检查布局完整性后，`arcset export` 生成 `arcset.json`；不复制 dataset SQLite。

## 2. 领域模型

```text
dataset SQLite
  ├── t_file
  ├── t_segment
  └── t_shard(DATA)
        │
        └── dataset_uid ──> PG t_dataset_ref ──r_arcset_dataset_ref──> t_arcset
                                │                                         │
                                └── t_dataset_shard_summary               └── t_stripe
                                                                                └── t_shard(DATA/EC/PAD)
                                                                                      └── t_shard_replica
```

| 实体 | 存储 | 说明 |
|------|------|------|
| dataset | 每 dataset 一个 SQLite | 不可变文件集合，从磁盘目录递归扫描创建 |
| dataset 摘要 / shard 摘要 | PostgreSQL | `t_dataset_ref` / `t_dataset_shard_summary`；供不打开 SQLite 的检索，配置 PG 时由 packfs 登记 |
| arcset | PostgreSQL | 多个 dataset 的聚合容器；只直接引用 stripe |
| stripe | PostgreSQL | 一条 k+m 条带；拥有该条带的全部 shard |
| shard（dataset 层） | dataset SQLite | 打包后的 DATA shard，含 BLAKE3 checksum |
| shard（arcset 层） | PostgreSQL | DATA/EC/PAD 的布局与全局清单；归属 stripe |
| segment | dataset SQLite | shard 内一个片段，对应源文件的某个字节范围 |
| file | dataset SQLite | dataset 内的单个文件记录 |

对象模型、状态和 `t_stripe` 设计见 [objects.md](objects.md)。

## 3. 核心流程

```text
dataset create（计划）
  -> shard pack + dataset import-shard（逐个 DATA shard）
  -> dataset mark-built（校验 checksum/数量，冻结 SQLite）
  -> arcset append（注册 relation，不冻结 dataset）
  -> arcset import-data-shard（登记 DATA placement）
  -> stripe pad -> arcset import-parity
  -> stripe ec -> arcset import-parity
  -> stripe list / stripe show（只读检查）
  -> stripe validate --arcset-id=ID --group=0 --stripe-seq=N（外部按 stripe 循环）
  -> 失败时 stripe recover --arcset-id=ID --group=G --stripe-seq=S -> arcset import-recovered
  -> arcset complete -> arcset export
```

- dataset 与 arcset 之间用 `dataset_uid` + `dataset_seq` 逻辑关联，无跨库外键。
- 控制面只写 SQLite/PG；数据面命令输出 TSV/文件，控制面再导入。
- `dataset create` 写入 `metadata["shard_count"]` 等摘要；配置 PG 时自动登记 `t_dataset_ref` / `t_dataset_shard_summary`；`dataset mark-built` 检查实际 shard 数并同步最终摘要；`stripe validate` 检查选中 stripe 的 DATA 数量；全量 `shard_count` 由外部汇总。实际大于预期时告警并更新；实际小于预期报错；未设置则跳过。
- dataset 实际读取（unpack/copy/FUSE 等）更新 PG `last_access_at`；列表/检索/`shard path`/verify/fsck 不更新。
- `arcset complete` 只检查 PG 布局完整性并置 `completed`；不读 shard、不更新 `health`。`completed` 表示可导出，不表示全量校验通过。
- `arcset append` 校验 dataset 与 arcset 的 `format` / `compress` / `shard_max_bytes`；`shard_max_bytes` 必须 > 0 且一致，不一致直接报错，修改参数需新建 dataset/arcset。
- 不再使用 `dataset finalize`；首版不提供 `dataset rebuild` / `arcset rebuild`。
- 目标固定目录、副本与定位模型见 [shard-location.md](shard-location.md)；命令语义与状态矩阵见 [commands-db.md](commands-db.md)。

## 4. 存储分层

完整定义见 [storage-architecture.md](storage-architecture.md)。

| 层 | 存储 | 内容 |
|----|------|------|
| dataset | 每个 dataset 一个 SQLite，默认 `./dataset.db` | `t_dataset` / `t_file` / `t_segment` / `t_shard`（仅 DATA）/ `t_shard_replica`；应用自定义表可选 |
| 全局摘要 | 全局 PostgreSQL | `t_dataset_ref` / `t_dataset_shard_summary`；随 dataset 生命周期同步，支持 `last_access_at` |
| arcset | 全局 PostgreSQL | `t_arcset` / `r_arcset_dataset_ref` / `t_stripe` / `t_shard`（DATA/EC/PAD）/ `t_shard_replica` |
| 挂载 | 本机 OS 挂载表 | 不持久化；`t_fs_mount` 废弃 |

- 大部分业务字段在 JSON `metadata` 列中，表结构只保留 id、关联键和核心状态。
- 完整 DDL 以 `build/sqlite/dataset_schema.sql`、`build/postgres/arcset_schema.sql`（PG v1 baseline）和 `internal/db/postgres_migrations/` 为准；字段与命令对应关系见 [commands-db.md](commands-db.md)。

## 5. 状态模型

```text
dataset SQLite:  building ──shard pack/import──> built + frozen
                    ▲
                    └── arcset append 不冻结

stripe:          open ──pad/ec──> full ──import-parity──> ec_ready
                    ▲                 │                       │
                    └── stale <───────┴── import-data-shard / import-recovered ─┘

arcset:          building ──> completed
                    ▲             │
                    └── append ───┘
```

| 状态 | 实体 | 含义 |
|------|------|------|
| `building` / `built` | dataset SQLite | 计划已生成 / 所有 DATA shard 已 packed |
| frozen | dataset SQLite | `dataset mark-built` 后只读；append 不冻结 |
| `planned` / `packed` | dataset shard | 仅有计划 / 已有物理文件和 checksum |
| `open` / `full` / `ec_ready` / `stale` | stripe | 派生状态；`ec_state` 为 `none/pending/ready/stale` |
| `building` / `completed` | arcset | 生命周期状态；`build_phase` 查询时由 stripe 派生，不落库 |
| `ok` / `degraded` / `failed` | arcset health | 数据健康/恢复状态，与 status 正交 |

完整模型、操作矩阵和 `completed` 语义见 [arcset-lifecycle.md](arcset-lifecycle.md)；四类对象与 `t_stripe` 见 [objects.md](objects.md)。

## 6. 分组与压缩

- 分组结果直接写入 `t_shard` + `t_segment`，不再使用旧 `.def` 文件；`dataset create` 扫描源目录生成计划，`shard pack --dataset-seq=N` 生成单个 shard。
- `dataset import-shard` 写回 packed 状态和构建期副本；`dataset mark-built` 校验 checksum/数量，清空 SQLite 副本记录并冻结 SQLite。
- 压缩取值：不压缩、`zstd`、`xz`、`segment:zstd`、`segment:xz`；`zstd_seekable` 未实现。
- 格式、分组、并行打包、ISO 与 PAD 命名见 [packaging.md](packaging.md)；命令参数见 [commands-db.md](commands-db.md)。

## 7. EC 纠删码

基于 Reed-Solomon，将 k 个 data shard 编码为 k+m 个 shard，允许丢失任意 ≤m 个。

- 参数约束：k 范围 1..24；m 为 0 或 `{2,4,6}`；工程约束 `k+m ≤ 24`。
- `m=0` 表示不启用 EC，只生成 k 个 DATA shard，无 EC/PAD。
- 100GB 级 shard 必须使用 [ec-streaming.md](ec-streaming.md) 的分块流式编码/恢复/校验，禁止整 shard 读入内存。
- EC/PAD 命名、条带/分区计算、PAD 替换见 [arcset-lifecycle.md](arcset-lifecycle.md)。
- 恢复：定位 stripe/position -> 收集存活 shard -> 分块重建 -> 流式校验；重建 BLAKE3 必须与原记录一致，不更新 checksum。
- `m=0` 时任意 DATA shard 丢失都无法恢复。
- 首版不实现 `arcset rebuild`；修改 EC 参数需新建 arcset 重新构建。

## 8. WebUI / API

`packfs-webui` 是独立 HTTP server，内嵌前端静态资源；dataset 端点读独立 SQLite，arcset 端点使用 `PACKFS_PG_URL`。未配置 PG 时 dataset 功能仍可用，arcset 相关端点返回 503。WebUI 与 CLI 共用元数据面逻辑，数据面命令由流水线 worker/CLI 执行。

完整端点、职责边界和未实现项见 [api-webui.md](api-webui.md)；单机串行 job 见 [webui-workflow.md](webui-workflow.md)。

## 9. 幂等性与一致性

- dataset SQLite：`dataset import-shard` 按 `(dataset, seq)` 幂等 upsert。
- PG：`t_stripe` 按 `(arcset, group_no, stripe_seq)` 幂等；`t_shard` 按 `(stripe, pos)` 和 `(dataset_ref, seq)` 幂等；`arcset import-data-shard` / `import-recovered` / `import-parity` 可按 checksum 重试。
- 控制面串行：同一 stripe 的 import/ec/validate/complete 由外部 router 串行调用；packfs 不内置 arcset 锁。
- 数据面可并行：dataset shard 打包、stripe EC 编码、副本复制可以并行；同一 shard/stripe 必须幂等。

细节见 [storage-architecture.md](storage-architecture.md)、[commands-db.md](commands-db.md)、[arcset-lifecycle.md](arcset-lifecycle.md)。

## 10. 文档地图

| 主题 | 文档 |
|------|------|
| 系统概览、领域模型、核心流程 | 本文 |
| 四类对象、状态、关系、`t_stripe` | [objects.md](objects.md) |
| 两层数据库 schema | [storage-architecture.md](storage-architecture.md) |
| 固定目录、副本、定位、增量 | [shard-location.md](shard-location.md) |
| arcset 生命周期、容量、EC/PAD、状态机 | [arcset-lifecycle.md](arcset-lifecycle.md) |
| EC 流式编解码 | [ec-streaming.md](ec-streaming.md) |
| 命令语义、DB 字段 | [commands-db.md](commands-db.md) |
| 打包格式、分组、压缩、ISO | [packaging.md](packaging.md) |
| 下游交接与 `arcset.json` | [downstream-handoff.md](downstream-handoff.md) |
| API / WebUI | [api-webui.md](api-webui.md)、[webui-workflow.md](webui-workflow.md) |
| FUSE | [fuse.md](fuse.md) |
| 平台与测试 | [platform.md](platform.md) |
| 术语 | [glossary.md](glossary.md) |
| 数据面 I/O、性能、执行、基准 | [../data-plane/README.md](../data-plane/README.md) |
