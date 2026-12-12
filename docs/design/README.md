# packfs 概要设计（讨论稿）

> 2026-10-23 起，缺口与后续功能先在此做概要设计。每篇只回答“现状 → 目标 → 设计要点 → 待决问题”，确认后再实现。
> **文档约定**：packfs 单向面向“下游存储系统”，不感知其具体实现，也不出现其产品名；讨论稿同样只使用“下游存储系统”。

## 模块边界

- **packfs**：文件 → dataset SQLite → shard → EC → arcset（completed）+ arcset.json。只做数据处理与命名，不碰下游介质硬件。
- **下游存储系统**：arcset 注册 → 分区/介质分配 → 写入/取回 → 校验/故障恢复。
- **解耦接口**：shard 文件命名 + `arcset.json`。命名决定 shard 属于哪个分区（介质）；packfs 不感知 barcode、槽位、驱动器。

## 文档索引

| 文档 | 内容 | 优先级 | 状态 |
|------|------|--------|------|
| [overview.md](overview.md) | 系统概览、领域模型、核心流程、文档地图 | P0 | 初稿 |
| [roadmap.md](roadmap.md) | 当前功能缺口、优先级、执行顺序与性能待办 | P0 | 2026-12-07 |
| [objects.md](objects.md) | 四类对象 arcset/dataset/stripe/shard、状态、关系、命令分层、t_stripe | P0 | 目标设计（2026-12-07） |
| [../data-plane/README.md](../data-plane/README.md) | 数据面 I/O、性能、执行模型、基准索引 | P0 | 已重组，逐步补充 |
| [storage-architecture.md](storage-architecture.md) | 两层数据库：dataset SQLite + 全局 PostgreSQL | P0 | 已确认 |
| [checksum.md](checksum.md) | checksum 字段命名、BLAKE3 算法与库选型、并发控制 | P0 | 已实现（2026-12-12） |
| [shard-location.md](shard-location.md) | 固定目录、逻辑 shard/物理副本、定位、交接、增量构建 | P0 | 部分实现（核心）；固定目录/副本回退已实现，node_root 为目标 |
| [ec-streaming.md](ec-streaming.md) | 100GB shard 的流式 EC 编解码/恢复/校验 | P0 | 已确认；stripe 命令迁移待代码 |
| [validate.md](validate.md) | stripe 级 DATA checksum、dataset 校验流水线、EC 加载与恢复 | P0 | 已实现（2026-12-07） |
| [../data-plane/local-io.md](../data-plane/local-io.md) | 百 GB 级 shard 分块流式 I/O、checksum 生命周期、设备自适应、tmpfs 与基准扩展 | P0 | P0 代码完成，待 dcu 验证；bin 双路径/EC/recover/preload/unpack/copy 已接入 |
| [../data-plane/ec-benchmark.md](../data-plane/ec-benchmark.md) | 8+4 shard EC 生成/校验/恢复的测试口径、SOP 和优化基线 | P1 | 初稿；P1a 5GB/25GB 已完成，P1b 暂不触发 |
| [../data-plane/benchmark.md](../data-plane/benchmark.md) | validate/recover/pack/unpack/copy 与原始数据加载实验计划 | P1 | 初稿；validate 已改为 stripe 级 DATA checksum；pack/unpack/copy 基准待做 |
| [glossary.md](glossary.md) | 分区/分区组/条带等术语统一 | P0 | 已确认 |
| [arcset-lifecycle.md](arcset-lifecycle.md) | arcset 定义、容量模型、构建/校验/恢复状态机、命名 | P0 | 已实现（核心） |
| [commands-db.md](commands-db.md) | 数据面/元数据面命令、DB 字段、实施顺序 | P0 | 已实现（核心） |
| [downstream-handoff.md](downstream-handoff.md) | 命名契约、manifest、分区映射 | P0 | 讨论中 |
| [app-shard-naming.md](app-shard-naming.md) | 平台缺省计划与外部 plan 文件契约 | P1 | 已定稿（2026-12-08）：`dataset create --plan-file`；WebUI 可选 plan_file |
| [fuse.md](fuse.md) | mount/unmount/fsck、arcset 挂载、OS 挂载表 | P0 | 已实现（Linux 实测通过） |
| [api-webui.md](api-webui.md) | API 端点、WebUI 页签、剩余缺口 | P0 | API 新端点已实现；WebUI 已拆为独立服务；串行 job 已接入 |
| [webui-workflow.md](webui-workflow.md) | WebUI 单机串行 job、REST job 接口、CLI 数据面执行；生产由 scalebox 接管 | P1 | MVP 已实现 |
| [packaging.md](packaging.md) | 压缩校验、输出目录、分组计划、并行、ISO、分布式约定 | P1 | 已实现（核心）；旧 scalebox 示例已删除 |
| [platform.md](platform.md) | PostgreSQL、测试、文档同步、补全 | P1 | PG 版本化已完成；测试/补全部分 |

## 文档权威来源

同一主题只保留一个权威定义，其他文档链接，不再重复：

| 主题 | 权威文档 | 说明 |
|------|----------|------|
| 两层存储总览、schema 清单 | [storage-architecture.md](storage-architecture.md) | DDL 以 `build/sqlite/dataset_schema.sql`、`build/postgres/arcset_schema.sql`（v1 baseline）和 `internal/db/postgres_migrations/` 为准 |
| checksum 字段、哈希算法、BLAKE3 库与并发 | [checksum.md](checksum.md) | 所有 `checksum` 字段、JSON key、TSV 表头和 manifest 以此为准 |
| 固定目录、规范路径、partition、副本、定位、交接、增量 | [shard-location.md](shard-location.md) | 与旧文档相关章节冲突时以本文为准 |
| 数据面总体目标、范围、profile、基准索引 | [../data-plane/README.md](../data-plane/README.md) | |
| 数据面操作字节/流数/缓存/CPU 模型 | [../data-plane/workloads.md](../data-plane/workloads.md) | |
| 数据面执行流水线、I/O 与计算重叠、背压 | [../data-plane/execution.md](../data-plane/execution.md) | |
| 硬件 profile 与操作选择 | [../data-plane/profiles.md](../data-plane/profiles.md) | |
| 百 GB 级数据面 I/O、checksum 生命周期、I/O profile | [../data-plane/local-io.md](../data-plane/local-io.md) | |
| 数据面加载/搬运、pack/unpack/copy、validate/recover 实验计划 | [../data-plane/benchmark.md](../data-plane/benchmark.md) | |
| EC 生成/校验/恢复专项基准 | [../data-plane/ec-benchmark.md](../data-plane/ec-benchmark.md) | |
| 对象模型、arcset/stripe/shard 关系、t_stripe | [objects.md](objects.md) | 四类对象、状态、命令分层与表结构 |
| 命令语义、状态矩阵 | [commands-db.md](commands-db.md) | |
| arcset 生命周期、容量、EC/PAD、状态机 | [arcset-lifecycle.md](arcset-lifecycle.md) | |
| stripe 级 DATA 校验、EC 加载与恢复 | [validate.md](validate.md) | |
| 命名契约、`arcset.json` | [downstream-handoff.md](downstream-handoff.md) | |
| 应用自定义 shard 命名边界 | [app-shard-naming.md](app-shard-naming.md) | 平台默认序号命名；应用脚本负责特定命名 |
| 打包格式、分组、并行 | [packaging.md](packaging.md) | 旧 shard 分组 `.def` 已移除，分组计划落在 `t_shard`/`t_segment`；`examples/astro/dataset-1.def`、`dataset-2.def` 仅为仿真配置 |
| 总览 | [overview.md](overview.md) | 只保留概要，细节链接到专题 |
| 术语 | [glossary.md](glossary.md) | |

## 当前状态（2026-12）

已实现并验收：

- dataset：`dataset create` 计划、`shard pack`、`dataset import-shard`、`dataset mark-built`、`dataset list-shards`、副本登记。
- arcset 控制面：`create`、`append`（不冻结）、`import-data-shard`、`import-parity`、`import-recovered`、`complete`、`expand`、`export`、`list/show`。complete 只做布局完整性检查。
- 数据面：`shard pack/preload/unpack/copy/verify/path`、`stripe list/show/pad/ec/validate/recover`。EC/PAD/recover 只输出文件和 TSV。P0 流式路径和 `--io-mode=stream|legacy` 已接入。
- FUSE：dataset/arcset 索引、bin/tar 读取、`fs mount/list/umount/fsck`、OS 挂载表；Linux FUSE3 实测通过。
- `examples/astro/MANUAL.md` 与 `examples/astro/full-pipeline.sh` 已按新 CLI 更新。
- WebUI 已拆为独立 `packfs-webui` 并切换到新 API（分页、shard 详情、副本、import-recovered）；旧 API、`makeec`、`recoverec.Run`、旧 astro 示例已删除。

`objects.md` 定义四类对象和 `stripe` 命令；旧 `shard ec/pad/recover`、`arcset validate/recover`、`arcset import-shard/import-ec` 已移除。

尚未完成：

- 固定目录 create 默认路径和发现链路已落地：`PACKFS_STORE_ROOT`/`--store-root` 下使用 `$STORE_ROOT/datasets/<dataset_key>/` 和 `$STORE_ROOT/arcsets/<arcset_key>/`；`dataset list`、WebUI、`fs mount --source-root` 已识别嵌套布局；`node_root` 仍待补。
- dataset 的 `shard copy/verify`、`shard unpack --dataset-seq`、FUSE 挂载和 `fsck --dataset-db` 已接入 `t_shard_replica` 与可选 PG 回退；`shard unpack` 全量模式仍只读 `shard_root`。
- macOS + osxfuse 环境未能完成真实挂载；Linux 已验收。
- 尚无 100GB 级内存基准、PG 迁移断点/故障测试和 WebUI 浏览器自动化。

## 待确认的核心问题

1. PG 的部署、备份与高可用方案（后续再定）。
